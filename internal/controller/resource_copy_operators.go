package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// These copies are Go code and not ResourceClasses because they must read the original: a CloudNativePG
// Cluster has a primary to take the snapshot of, and a SecretStore has ExternalSecrets that use it.

var clusterGVK = schema.GroupVersionKind{Group: "postgresql.cnpg.io", Version: "v1", Kind: "Cluster"}

// planClusterCopy makes a CloudNativePG Cluster with one instance like an existing one: empty, or restored
// from a snapshot of its primary.
func (e *resourceEngine) planClusterCopy(ctx context.Context, r resolvedResource, base vars) (*resourcePlan, error) {
	params, err := renderParams(r, map[string]previewv1alpha1.ResourceParam{
		"database":       optionalParam("app"),
		"snapshot":       optionalParam(""),
		"walSnapshot":    optionalParam(""),
		"latestSnapshot": optionalParam("false"),
		"snapshotClass":  optionalParam(""),
	}, base)
	if err != nil {
		return nil, err
	}
	param := func(name string) string { return params["Param."+name].text }
	ns, name := e.namespace(), base["Name"].text
	source := &unstructured.Unstructured{}
	source.SetGroupVersionKind(clusterGVK)
	if err := e.Get(ctx, types.NamespacedName{Namespace: ns, Name: r.From.Name}, source); err != nil {
		return nil, fmt.Errorf("get Cluster %s: %w", r.From.Name, err)
	}
	wal, _, _ := unstructured.NestedMap(source.Object, "spec", "walStorage")
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(clusterGVK)
	if err := e.reader.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, live); err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("get Cluster %s: %w", name, err)
	}

	plan := &resourcePlan{}
	bootstrap := map[string]any{"initdb": map[string]any{"database": param("database"), "owner": "app"}}
	if r.Data == previewv1alpha1.ResourceDataSnapshot {
		data, walData := param("snapshot"), param("walSnapshot")
		switch {
		case data != "":
		case param("latestSnapshot") == "true":
			// Keep the snapshot that the copy started from: newer ones appear while it runs, and old ones expire.
			started := func(volume string) string {
				from, _, _ := unstructured.NestedString(live.Object, "spec", "bootstrap", "recovery", "volumeSnapshots", volume, "name")
				return from
			}
			if data, walData = started("storage"), started("walStorage"); data != "" {
				break
			}
			if data, walData, err = e.latestClusterSnapshots(ctx, r.From.Name); err != nil {
				return nil, err
			}
			if data == "" {
				plan.waiting = fmt.Sprintf("Waiting for a ready VolumeSnapshot with the label cnpg.io/cluster=%s (backups to object storage do not make one)", r.From.Name)
				return plan, nil
			}
		default:
			primary := clusterPrimary(source, r.From.Name)
			data = name
			if _, _, err := e.planSnapshot(ctx, plan, primary, data, param("snapshotClass")); err != nil {
				return nil, err
			}
			if len(wal) > 0 {
				walData = safeResourceName(name, "wal")
				if _, _, err := e.planSnapshot(ctx, plan, primary+"-wal", walData, param("snapshotClass")); err != nil {
					return nil, err
				}
			}
			if plan.waiting != "" {
				return plan, nil
			}
		}
		snapshots := map[string]any{"storage": map[string]any{"name": data, "kind": "VolumeSnapshot", "apiGroup": volumeSnapshotGVK.Group}}
		if walData != "" && len(wal) > 0 {
			snapshots["walStorage"] = map[string]any{"name": walData, "kind": "VolumeSnapshot", "apiGroup": volumeSnapshotGVK.Group}
		}
		bootstrap = map[string]any{"recovery": map[string]any{"volumeSnapshots": snapshots}}
	}

	// No backup, externalClusters or replica settings, so that the copy never writes to the archive of the original.
	spec := map[string]any{"instances": int64(1), "bootstrap": bootstrap, "storage": map[string]any{"size": "10Gi"}}
	for _, key := range []string{
		"imageName", "imageCatalogRef", "imagePullPolicy", "imagePullSecrets", "postgresUID", "postgresGID", "storage", "walStorage",
		"postgresql", "resources", "affinity", "nodeSelector", "tolerations", "priorityClassName", "seccompProfile", "env",
	} {
		if v, ok, _ := unstructured.NestedFieldCopy(source.Object, "spec", key); ok {
			spec[key] = v
		}
	}
	cluster := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	cluster.SetGroupVersionKind(clusterGVK)
	cluster.SetName(name)
	plan.objects = append(plan.objects, cluster)

	phase, _, _ := unstructured.NestedString(live.Object, "status", "phase")
	instances, _, _ := unstructured.NestedInt64(live.Object, "status", "readyInstances")
	if phase != "Cluster in healthy state" && instances < 1 {
		plan.waiting = fmt.Sprintf("Waiting for Cluster %s to become healthy (%s)", name, phase)
		return plan, nil
	}

	plan.outputs = func(map[string]string) (map[string]value, error) {
		secrets := []string{name + "-app", name + "-superuser", r.From.Name + "-app"}
		if r.origin < fromCaller {
			secrets = append(secrets, r.From.Name+"-superuser") // also opens the original
		}
		user, password, err := e.clusterCredentials(ctx, secrets)
		if err != nil {
			return nil, err
		}
		host := name + "-rw." + ns + ".svc"
		u := url.URL{Scheme: "postgresql", User: url.UserPassword(user, password), Host: host + ":5432", Path: "/" + param("database")}
		return map[string]value{
			"url":      {text: u.String(), secret: true},
			"host":     {text: host},
			"port":     {text: "5432"},
			"user":     {text: user, secret: true},
			"password": {text: password, secret: true},
			"database": {text: param("database")},
		}, nil
	}
	plan.env = map[string]string{"DATABASE_URL": "url"}
	return plan, nil
}

// clusterCredentials returns the user and password in the first Secret that has them. A Cluster restored from
// a snapshot has the users of the original.
func (e *resourceEngine) clusterCredentials(ctx context.Context, secrets []string) (user, password string, err error) {
	for _, name := range secrets {
		sec := &corev1.Secret{}
		if err := e.Get(ctx, types.NamespacedName{Namespace: e.namespace(), Name: name}, sec); apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return "", "", fmt.Errorf("get Secret %s: %w", name, err)
		}
		if user, password := string(sec.Data["username"]), string(sec.Data["password"]); user != "" && password != "" {
			return user, password, nil
		}
	}
	return "", "", fmt.Errorf("found no username and password in the Secrets %s", strings.Join(secrets, ", "))
}

// clusterPrimary returns the volume of the instance that has the newest data.
func clusterPrimary(source *unstructured.Unstructured, name string) string {
	for _, field := range []string{"currentPrimary", "targetPrimary"} {
		if primary, _, _ := unstructured.NestedString(source.Object, "status", field); primary != "" {
			return primary
		}
	}
	return name + "-1"
}

// latestClusterSnapshots finds the newest ready snapshot of a Cluster, and the snapshot of its WAL volume
// from the same backup, or else the newest one.
func (e *resourceEngine) latestClusterSnapshots(ctx context.Context, cluster string) (data, wal string, err error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(volumeSnapshotGVK.GroupVersion().WithKind("VolumeSnapshotList"))
	if err := e.List(ctx, list, client.InNamespace(e.namespace()), client.MatchingLabels{"cnpg.io/cluster": cluster}); err != nil {
		return "", "", fmt.Errorf("list the VolumeSnapshots of Cluster %s: %w", cluster, err)
	}
	taken := func(s *unstructured.Unstructured) time.Time {
		raw, _, _ := unstructured.NestedString(s.Object, "status", "creationTime")
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			return t
		}
		return s.GetCreationTimestamp().Time
	}
	newest := func(wantWAL bool, backup string) *unstructured.Unstructured {
		var best *unstructured.Unstructured
		for i := range list.Items {
			s := &list.Items[i]
			ready, _, _ := unstructured.NestedBool(s.Object, "status", "readyToUse")
			isWAL := s.GetLabels()["cnpg.io/pvcRole"] == "PG_WAL" || strings.HasSuffix(s.GetName(), "-wal")
			if !ready || isWAL != wantWAL || s.GetLabels()["app.kubernetes.io/managed-by"] == "klados" ||
				(backup != "" && s.GetLabels()["cnpg.io/backupName"] != backup) {
				continue
			}
			if best == nil || taken(s).After(taken(best)) || (taken(s).Equal(taken(best)) && s.GetName() > best.GetName()) {
				best = s
			}
		}
		return best
	}
	newestData := newest(false, "")
	if newestData == nil {
		return "", "", nil
	}
	newestWAL := newest(true, newestData.GetLabels()["cnpg.io/backupName"])
	if newestWAL == nil {
		newestWAL = newest(true, "")
	}
	if newestWAL != nil {
		wal = newestWAL.GetName()
	}
	return newestData.GetName(), wal, nil
}

const esoGroup = "external-secrets.io"

// planSecretStoreCopy copies a SecretStore of the External Secrets Operator, usually to point it at a Vault
// of the preview, and the ExternalSecrets that the services of the preview use.
func (e *resourceEngine) planSecretStoreCopy(ctx context.Context, r resolvedResource, base vars) (*resourcePlan, error) {
	params, err := renderParams(r, map[string]previewv1alpha1.ResourceParam{
		"server":          optionalParam(""),
		"path":            optionalParam(""),
		"version":         optionalParam(""),
		"namespace":       optionalParam(""),
		"tokenSecretName": optionalParam(""),
		"tokenSecretKey":  optionalParam("token"),
		"externalSecrets": optionalParam(""),
	}, base)
	if err != nil {
		return nil, err
	}
	param := func(name string) string { return params["Param."+name].text }
	if params["Param.tokenSecretName"].origin == fromCaller {
		return nil, fmt.Errorf("param %q names an existing Secret; only a ServiceProfile may choose it (use {{.Resource.<name>.secretName}})", "tokenSecretName")
	}
	for _, name := range []string{"server", "path", "namespace"} {
		if params["Param."+name].origin == fromCaller && param(name) != "" && param("tokenSecretName") == "" {
			return nil, fmt.Errorf("param %q also needs %q, because a preview may not use the login of the original store there", name, "tokenSecretName")
		}
	}

	ns, name := e.namespace(), base["Name"].text
	version, err := e.esoVersion(ctx)
	if err != nil {
		return nil, err
	}
	gvk := func(kind string) schema.GroupVersionKind {
		return schema.GroupVersionKind{Group: esoGroup, Version: version, Kind: kind}
	}
	source := &unstructured.Unstructured{}
	source.SetGroupVersionKind(gvk(r.From.Kind))
	key := types.NamespacedName{Namespace: ns, Name: r.From.Name}
	if r.From.Kind == "ClusterSecretStore" {
		key.Namespace = ""
	}
	if err := e.Get(ctx, key, source); err != nil {
		return nil, fmt.Errorf("get %s %s: %w", r.From.Kind, r.From.Name, err)
	}
	store := &unstructured.Unstructured{Object: map[string]any{}}
	store.SetGroupVersionKind(gvk("SecretStore"))
	store.SetName(name)
	store.SetAnnotations(map[string]string{AnnotationReadyCondition: "Ready"})
	spec, _, err := unstructured.NestedMap(source.Object, "spec")
	if err != nil || spec == nil {
		return nil, fmt.Errorf("%s %s has no spec", r.From.Kind, r.From.Name)
	}
	// The conditions say which namespaces may use a ClusterSecretStore. A SecretStore has none.
	if conditions, _, _ := unstructured.NestedSlice(spec, "conditions"); len(conditions) > 0 && r.origin == fromCaller {
		return nil, fmt.Errorf("%s %s limits which namespaces may use it; only a ServiceProfile may copy it", r.From.Kind, r.From.Name)
	}
	delete(spec, "conditions")
	for _, field := range []string{"server", "path", "version", "namespace"} {
		if v := param(field); v != "" {
			if err := unstructured.SetNestedField(spec, v, "provider", "vault", field); err != nil {
				return nil, fmt.Errorf("param %q only works with a Vault provider: %w", field, err)
			}
		}
	}
	if secret := param("tokenSecretName"); secret != "" {
		if err := unstructured.SetNestedMap(spec, map[string]any{"tokenSecretRef": map[string]any{"name": secret, "key": param("tokenSecretKey")}}, "provider", "vault", "auth"); err != nil {
			return nil, fmt.Errorf("param %q only works with a Vault provider: %w", "tokenSecretName", err)
		}
	}
	store.Object["spec"] = spec
	plan := &resourcePlan{objects: []*unstructured.Unstructured{store}, replaces: map[string]string{}}

	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(gvk("ExternalSecretList"))
	if err := e.List(ctx, list, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list ExternalSecrets: %w", err)
	}
	named := map[string]bool{}
	for _, n := range strings.Split(param("externalSecrets"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			named[n] = true
		}
	}
	discover := len(named) == 0
	for i := range list.Items {
		es := &list.Items[i]
		target, _, _ := unstructured.NestedString(es.Object, "spec", "target", "name")
		if target == "" {
			target = es.GetName()
		}
		refName, _, _ := unstructured.NestedString(es.Object, "spec", "secretStoreRef", "name")
		refKind, _, _ := unstructured.NestedString(es.Object, "spec", "secretStoreRef", "kind")
		if refKind == "" {
			refKind = "SecretStore"
		}
		_, used := e.podSecrets[target]
		fromStore := refName == r.From.Name && refKind == r.From.Kind
		if es.GetLabels()["app.kubernetes.io/managed-by"] == "klados" || !(named[es.GetName()] || (discover && used && fromStore)) {
			continue
		}
		if !fromStore {
			return nil, fmt.Errorf("ExternalSecret %s uses %s %s, not the store that this resource copies", es.GetName(), refKind, refName)
		}
		if !used && params["Param.externalSecrets"].origin == fromCaller {
			return nil, fmt.Errorf("ExternalSecret %s fills Secret %s, which no service of the preview uses; only a ServiceProfile may copy it", es.GetName(), target)
		}
		delete(named, es.GetName())

		esSpec, _, err := unstructured.NestedMap(es.Object, "spec")
		if err != nil {
			return nil, fmt.Errorf("ExternalSecret %s: %w", es.GetName(), err)
		}
		plan.replaces[target] = safeResourceName(target, name)
		esSpec["secretStoreRef"] = map[string]any{"kind": "SecretStore", "name": name}
		for field, v := range map[string]string{"name": plan.replaces[target], "creationPolicy": "Owner", "deletionPolicy": "Delete"} {
			if err := unstructured.SetNestedField(esSpec, v, "target", field); err != nil {
				return nil, fmt.Errorf("ExternalSecret %s: %w", es.GetName(), err)
			}
		}
		cp := &unstructured.Unstructured{Object: map[string]any{"spec": esSpec}}
		cp.SetGroupVersionKind(gvk("ExternalSecret"))
		cp.SetName(safeResourceName(es.GetName(), name))
		cp.SetAnnotations(map[string]string{AnnotationReadyCondition: "Ready"})
		plan.objects = append(plan.objects, cp)
	}
	for missing := range named {
		return nil, fmt.Errorf("ExternalSecret %s does not exist", missing)
	}
	plan.outputs = func(map[string]string) (map[string]value, error) {
		return map[string]value{"name": {text: name}}, nil
	}
	return plan, nil
}

// esoVersion returns the version of the External Secrets API that the cluster serves.
func (e *resourceEngine) esoVersion(ctx context.Context) (string, error) {
	for _, version := range []string{"v1", "v1beta1"} {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(schema.GroupVersionKind{Group: esoGroup, Version: version, Kind: "ExternalSecretList"})
		err := e.List(ctx, list, client.InNamespace(e.namespace()), client.Limit(1))
		if err == nil {
			return version, nil
		}
		if !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) && !runtime.IsNotRegisteredError(err) {
			return "", fmt.Errorf("list ExternalSecrets: %w", err)
		}
	}
	return "", fmt.Errorf("the External Secrets Operator is not installed in this cluster")
}

func selfSignedCertificate(now time.Time, dnsNames ...string) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "klados-preview"},
		DNSNames:              dnsNames,
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}
