package postgres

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
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

const ephemeralTLSMountPath = "/etc/klados-postgres-tls"

func ephemeralStorage(preview *previewv1alpha1.PreviewEnvironment) *previewv1alpha1.PostgresStorageSpec {
	if preview.Spec.Postgres == nil {
		return nil
	}
	return preview.Spec.Postgres.Storage
}

func ephemeralTLSEnabled(preview *previewv1alpha1.PreviewEnvironment) bool {
	return preview.Spec.Postgres != nil && preview.Spec.Postgres.TLS != nil && preview.Spec.Postgres.TLS.Enabled
}

func ephemeralPGTLSSecretName(previewName string) string {
	return safeKubeName("pg-ephem-tls", previewName)
}

// ensureStorage creates or updates the volume claim of the ephemeral Postgres pod, and deletes it when
// spec.postgres.storage is gone. The API server rejects changes that a claim does not support.
func (p *EphemeralSchemaProvisioner) ensureStorage(ctx context.Context, c client.Client, preview *previewv1alpha1.PreviewEnvironment, opts Options) error {
	name := ephemeralPGName(preview.Name)
	key := types.NamespacedName{Namespace: preview.Spec.BaseNamespace, Name: name}
	storage := ephemeralStorage(preview)
	if storage == nil {
		pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: name}}
		return deleteIfOwned(ctx, c, pvc, "PersistentVolumeClaim", preview.Name)
	}
	size, err := resource.ParseQuantity(storage.Size)
	if err != nil {
		return fmt.Errorf("invalid postgres.storage.size %q: %w", storage.Size, err)
	}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, key, pvc); apierrors.IsNotFound(err) {
		pvc = &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: key.Namespace, Labels: ephemeralPGManagedLabels(preview.Name)},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				StorageClassName: storage.StorageClassName,
				Resources:        corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: size}},
			},
		}
		setOwnerRefIfSameNamespace(preview, pvc, opts.Scheme)
		return c.Create(ctx, pvc)
	} else if err != nil {
		return err
	}
	if err := assertOwnedByPreview("PersistentVolumeClaim", pvc, preview.Name); err != nil {
		return err
	}
	if !pvc.DeletionTimestamp.IsZero() {
		return fmt.Errorf("the old volume claim %s is still being deleted", name)
	}
	class := storage.StorageClassName
	sameClass := class == nil || (pvc.Spec.StorageClassName != nil && *class == *pvc.Spec.StorageClassName)
	if sameClass && size.Cmp(pvc.Spec.Resources.Requests[corev1.ResourceStorage]) == 0 {
		return nil
	}
	if !sameClass {
		pvc.Spec.StorageClassName = class
	}
	pvc.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: size}
	return c.Update(ctx, pvc)
}

// ephemeralStorageKey identifies the volume that holds the data, or is empty when the data lives in the pod.
func ephemeralStorageKey(ctx context.Context, c client.Client, ns, previewName string) string {
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: ephemeralPGName(previewName)}, pvc); err != nil ||
		!pvc.DeletionTimestamp.IsZero() || assertOwnedByPreview("PersistentVolumeClaim", pvc, previewName) != nil {
		return ""
	}
	return "pvc:" + string(pvc.UID)
}

// ensureTLSSecret creates a self-signed certificate for the ephemeral Postgres Service.
func (p *EphemeralSchemaProvisioner) ensureTLSSecret(ctx context.Context, c client.Client, preview *previewv1alpha1.PreviewEnvironment, opts Options) error {
	ns := preview.Spec.BaseNamespace
	name := ephemeralPGTLSSecretName(preview.Name)
	existing := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, existing); err == nil {
		return assertOwnedByPreview("Secret", existing, preview.Name)
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	host := ephemeralPGName(preview.Name)
	certPEM, keyPEM, err := selfSignedCertificate(opts.now(), host, host+"."+ns, host+"."+ns+".svc", host+"."+ns+".svc.cluster.local")
	if err != nil {
		return fmt.Errorf("create postgres certificate: %w", err)
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: ephemeralPGManagedLabels(preview.Name)},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM},
	}
	setOwnerRefIfSameNamespace(preview, sec, opts.Scheme)
	return c.Create(ctx, sec)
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
		Subject:               pkix.Name{CommonName: "klados-preview-postgres"},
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

// ephemeralConnection returns the connection variables, with an sslmode in the URLs when TLS is on.
func ephemeralConnection(preview *previewv1alpha1.PreviewEnvironment, db previewv1alpha1.PostgresDatabaseSpec, password, host, dbName string) (string, map[string]string) {
	connURL, envs := buildConnectionEnvVars(db, "klados", password, host, 5432, dbName)
	if !ephemeralTLSEnabled(preview) {
		return connURL, envs
	}
	mode := preview.Spec.Postgres.TLS.SSLMode
	if mode == "" {
		mode = "require"
	}
	tlsURL := connURL + "?sslmode=" + url.QueryEscape(mode)
	for k, v := range envs {
		if v == connURL {
			envs[k] = tlsURL
		}
	}
	return tlsURL, envs
}
