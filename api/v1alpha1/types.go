// Package v1alpha1 defines the cluster-scoped preview API.
package v1alpha1

import (
	"slices"

	m "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const Group = "platform.ohanyere.cv"
const Prefix = Group + "/"
const Version = Group + "/v1alpha1"

type Owner struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}
type Source struct {
	Repo string `json:"repo,omitempty"`
	PR   int64  `json:"pr,omitempty"`
	SHA  string `json:"sha,omitempty"`
}
type Variable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
type Database struct {
	Enabled bool   `json:"enabled"`
	Size    string `json:"size,omitempty"`
}
type Resources struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}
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
type PreviewEnvironment struct {
	m.TypeMeta   `json:",inline"`
	m.ObjectMeta `json:"metadata,omitempty"`
	Spec         Spec   `json:"spec"`
	Status       Status `json:"status,omitempty"`
}
type PreviewEnvironmentList struct {
	m.TypeMeta `json:",inline"`
	m.ListMeta `json:"metadata,omitempty"`
	Items      []PreviewEnvironment `json:"items"`
}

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

func (p *PreviewEnvironment) DeepCopyObject() runtime.Object { return p.DeepCopy() }

func (l *PreviewEnvironmentList) DeepCopyObject() runtime.Object {
	q := *l
	q.ListMeta = *l.ListMeta.DeepCopy()
	q.Items = make([]PreviewEnvironment, len(l.Items))
	for i := range l.Items {
		q.Items[i] = *l.Items[i].DeepCopy()
	}
	return &q
}

func Register(s *runtime.Scheme) {
	gv := schema.GroupVersion{Group: Group, Version: "v1alpha1"}
	s.AddKnownTypes(gv, &PreviewEnvironment{}, &PreviewEnvironmentList{})
	m.AddToGroupVersion(s, gv)
}
