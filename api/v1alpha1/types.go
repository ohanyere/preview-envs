// Package v1alpha1 defines the cluster-scoped preview API.
package v1alpha1

import (
	"slices"

	m "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Group identifies the platform API.
const Group = "platform.ohanyere.cv"

// Prefix scopes platform labels and annotations.
const Prefix = Group + "/"

// Version is the full API version of preview resources.
const Version = Group + "/v1alpha1"

// Owner identifies the person or agent requesting the preview.
type Owner struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Source links the preview to its repository and revision.
type Source struct {
	Repo string `json:"repo,omitempty"`
	PR   int64  `json:"pr,omitempty"`
	SHA  string `json:"sha,omitempty"`
}

// Variable is a literal environment setting for the application.
type Variable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Database requests an optional database allocation.
type Database struct {
	Enabled bool   `json:"enabled"`
	Size    string `json:"size,omitempty"`
}

// Resources specifies CPU and memory quantities.
type Resources struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// Spec describes the desired environment.
type Spec struct {
	Owner     Owner      `json:"owner"`
	Source    Source     `json:"source,omitempty,omitzero"`
	TaskID    string     `json:"taskId,omitempty"`
	Image     string     `json:"image"`
	Port      int32      `json:"port"`
	Env       []Variable `json:"env,omitempty"`
	Database  Database   `json:"database,omitempty,omitzero"`
	TTL       string     `json:"ttl"`
	Resources Resources  `json:"resources"`
	// Flat fields emitted by platformctl.
	Repo string `json:"repo,omitempty"`
	PR   int64  `json:"pr,omitempty"`
	DB   bool   `json:"db,omitempty"`
}

// Status records observed state and expiry.
type Status struct {
	NamespaceUID       string        `json:"namespaceUID,omitempty"`
	ReadyOnce          bool          `json:"readyOnce,omitempty"`
	Phase              string        `json:"phase,omitempty"`
	URL                string        `json:"url,omitempty"`
	Namespace          string        `json:"namespace,omitempty"`
	ExpiresAt          m.Time        `json:"expiresAt,omitempty"`
	Conditions         []m.Condition `json:"conditions,omitempty"`
	RetryCount         int           `json:"retryCount,omitempty"`
	NextRetry          *m.Time       `json:"nextRetry,omitempty"`
	ObservedGeneration int64         `json:"observedGeneration,omitempty"`
}

// PreviewEnvironment requests a temporary application namespace.
type PreviewEnvironment struct {
	m.TypeMeta   `json:",inline"`
	m.ObjectMeta `json:"metadata,omitempty"`
	Spec         Spec   `json:"spec"`
	Status       Status `json:"status,omitempty"`
}

// PreviewEnvironmentList contains preview requests returned by the API.
type PreviewEnvironmentList struct {
	m.TypeMeta `json:",inline"`
	m.ListMeta `json:"metadata,omitempty"`
	Items      []PreviewEnvironment `json:"items"`
}

// DeepCopy clones the request and its mutable fields.
func (p *PreviewEnvironment) DeepCopy() *PreviewEnvironment {
	if p == nil {
		return nil
	}
	q := *p
	q.ObjectMeta = *p.ObjectMeta.DeepCopy()
	q.Spec.Env = slices.Clone(p.Spec.Env)
	q.Status.Conditions = slices.Clone(p.Status.Conditions)
	q.Status.NextRetry = p.Status.NextRetry.DeepCopy()
	return &q
}

// DeepCopyObject implements runtime.Object.
func (p *PreviewEnvironment) DeepCopyObject() runtime.Object { return p.DeepCopy() }

// DeepCopyObject clones the list metadata and each request.
func (l *PreviewEnvironmentList) DeepCopyObject() runtime.Object {
	q := *l
	q.ListMeta = *l.DeepCopy()
	q.Items = make([]PreviewEnvironment, len(l.Items))
	for i := range l.Items {
		q.Items[i] = *l.Items[i].DeepCopy()
	}
	return &q
}

// Register adds preview kinds to a runtime scheme.
func Register(s *runtime.Scheme) {
	gv := schema.GroupVersion{Group: Group, Version: "v1alpha1"}
	s.AddKnownTypes(gv, &PreviewEnvironment{}, &PreviewEnvironmentList{})
	m.AddToGroupVersion(s, gv)
}
