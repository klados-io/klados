package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ResourceSpec is one thing a preview needs besides its services: a database, a cache, a queue, a sandbox
// runtime. It is made from a ResourceClass, or copied from something that runs in baseNamespace.
type ResourceSpec struct {
	// Name identifies the resource in the preview, for example in {{.Resource.<name>.<output>}}.
	Name string `json:"name"`

	// Class is the ResourceClass to use. Set either class or from.
	// +optional
	Class string `json:"class,omitempty"`

	// From copies an object that exists in baseNamespace. Set either class or from.
	// +optional
	From *ResourceSource `json:"from,omitempty"`

	// Data says what a copy starts with: "empty" volumes (default) or a "snapshot" of the source's volumes.
	// +optional
	Data ResourceData `json:"data,omitempty"`

	// Params are the settings of the class or the copy. Values may use {{.PreviewName}},
	// {{.BaseNamespace}} and {{.Resource.<name>.<output>}}.
	// +optional
	Params map[string]string `json:"params,omitempty"`

	// Env maps environment variables to outputs of the resource, for example DATABASE_URL: url.
	// Defaults to the variables that the class defines.
	// +optional
	Env map[string]string `json:"env,omitempty"`

	// Services lists the services that get the variables. Empty means all of them, or for a resource in a
	// ServiceProfile, the workloads of that profile.
	// +optional
	Services []string `json:"services,omitempty"`

	// Enabled set to false drops a resource that a ServiceProfile defines.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
}

// ResourceSource names an object in baseNamespace to copy.
type ResourceSource struct {
	// Kind is StatefulSet, Deployment, Cluster (CloudNativePG), SecretStore or ClusterSecretStore
	// (External Secrets Operator).
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// ResourceData says what the volumes of a copy start with.
type ResourceData string

const (
	ResourceDataEmpty    ResourceData = "empty"
	ResourceDataSnapshot ResourceData = "snapshot"
)

// IsEnabled reports whether the resource should exist.
func (r ResourceSpec) IsEnabled() bool { return r.Enabled == nil || *r.Enabled }

// Type describes what the resource is made from, for example "redis" or "StatefulSet/kafka". A resource
// whose type changes is deleted and made again.
func (r ResourceSpec) Type() string {
	if r.From == nil {
		return r.Class
	}
	t := r.From.Kind + "/" + r.From.Name
	if r.Data == ResourceDataSnapshot {
		t += " (snapshot)"
	}
	return t
}

// ResourceStatus is the observed state of one resource. Klados deletes a resource from this record alone,
// so it never depends on a class or profile that may be gone.
type ResourceStatus struct {
	Name    string `json:"name"`
	Type    string `json:"type,omitempty"`
	Ready   bool   `json:"ready"`
	Message string `json:"message,omitempty"`
	// Created is true once the create Job of the class has succeeded.
	Created bool `json:"created,omitempty"`
	// Objects are the objects that Klados made for the resource, in baseNamespace.
	Objects []ResourceObject `json:"objects,omitempty"`
	// Delete is the delete Job of the class, ready to run.
	Delete *HookJobSpec `json:"delete,omitempty"`
}

// ResourceObject refers to an object that belongs to a resource.
type ResourceObject struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

// ResourceDatabase says whether a resource is a database and who else uses it.
type ResourceDatabase string

const (
	// ResourceDatabaseOwn is a database that only this preview uses.
	ResourceDatabaseOwn ResourceDatabase = "Own"
	// ResourceDatabaseShared is a database that the baseline or other previews use too.
	ResourceDatabaseShared ResourceDatabase = "Shared"
)

// ResourceClassSpec describes how to make one kind of resource.
//
// Strings in objects, create, delete and outputs may use these placeholders: {{.PreviewName}},
// {{.BaseNamespace}}, {{.Name}} (a name for the objects of the resource), {{.Host}}, {{.SecretName}},
// {{.Param.<name>}}, {{.Secret.<name>}} and {{.JobOutput.<KEY>}}.
type ResourceClassSpec struct {
	// Params are the settings that the class accepts.
	// +optional
	Params map[string]ResourceParam `json:"params,omitempty"`

	// Secrets are secret values. Klados keeps the ones it generates in the Secret {{.SecretName}}.
	// +optional
	Secrets []ResourceSecret `json:"secrets,omitempty"`

	// Objects are the Kubernetes objects to create in baseNamespace.
	// +optional
	Objects []runtime.RawExtension `json:"objects,omitempty"`

	// Prepare is a Job that makes something previews share, such as a template database, before Create runs.
	// +optional
	Prepare *ResourcePrepare `json:"prepare,omitempty"`

	// Create is a Job that runs once, when the objects are ready. It can return values by writing KEY=value
	// lines to $KLADOS_OUTPUT_FILE. It may run again after a crash, so it must be safe to repeat.
	// +optional
	Create *HookJobSpec `json:"create,omitempty"`

	// Delete is a Job that runs before the objects are deleted.
	// +optional
	Delete *HookJobSpec `json:"delete,omitempty"`

	// Outputs are the values that services and other resources can use.
	// +optional
	Outputs map[string]string `json:"outputs,omitempty"`

	// Env is the default for the env of a resource.
	// +optional
	Env map[string]string `json:"env,omitempty"`

	// Database is "Own" or "Shared" when the resource is a database. Jobs taken from a Helm chart, such as
	// migrations, run only in previews whose databases are all their own.
	// +optional
	Database ResourceDatabase `json:"database,omitempty"`

	// Sleep stops the workloads of the resource while the preview sleeps. Leave it off when a restart would
	// lose data.
	// +optional
	Sleep bool `json:"sleep,omitempty"`

	// NetworkPolicy lets only pods of the same preview reach the resource. Defaults to true.
	// +optional
	NetworkPolicy *bool `json:"networkPolicy,omitempty"`

	// AllowedNamespaces may reach the resource too, for example the namespace of an operator.
	// +optional
	AllowedNamespaces []string `json:"allowedNamespaces,omitempty"`
}

// ResourcePrepare is a Job whose result all previews in baseNamespace share. Klados runs it before it makes a
// resource, unless the last run is younger than MaxAge. Its strings may only use {{.BaseNamespace}} and
// {{.Param.<name>}}, and no param that the preview itself has set.
type ResourcePrepare struct {
	// Key names the result, for example "{{.Param.host}}/{{.Param.template}}". Resources of the class with the
	// same key share one Job. It runs again when the Job changes.
	Key string `json:"key"`

	// MaxAge is how old the result may get, as a Go duration such as "24h". Klados does not run the Job when
	// it is empty.
	MaxAge string `json:"maxAge"`

	Job HookJobSpec `json:"job"`
}

// ResourceParam is a setting of a ResourceClass.
type ResourceParam struct {
	// +optional
	Description string `json:"description,omitempty"`

	// Default is used when the resource does not set the param. A param without a default is required.
	// +optional
	Default *string `json:"default,omitempty"`

	// Locked params can only be set in a ServiceProfile, not in a PreviewEnvironment.
	// +optional
	Locked bool `json:"locked,omitempty"`
}

// ResourceSecret is a secret value of a resource. Klados generates a random one unless from or certificate is set.
type ResourceSecret struct {
	Name string `json:"name"`

	// From reads the value from a Secret that exists in baseNamespace.
	// +optional
	From *ResourceSecretSource `json:"from,omitempty"`

	// Certificate makes a self-signed TLS certificate for {{.Host}}, in the keys <name>.crt and <name>.key.
	// +optional
	Certificate bool `json:"certificate,omitempty"`
}

// ResourceSecretSource points to a key of an existing Secret.
type ResourceSecretSource struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// ResourceClass teaches Klados how to make one kind of resource. It is cluster-scoped, because the objects
// in it are created with the permissions of the operator.
type ResourceClass struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec ResourceClassSpec `json:"spec,omitempty"`
}

// ResourceClassList contains a list of ResourceClass.
type ResourceClassList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ResourceClass `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ResourceClass{}, &ResourceClassList{})
}
