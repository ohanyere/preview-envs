package v1alpha1

import (
	"encoding/json"
	"testing"
	"time"

	m "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestWireAndCopy(t *testing.T) {
	s := runtime.NewScheme()
	Register(s)
	for _, wire := range []string{
		`{"owner":{"type":"human","id":"example"},"image":"app","source":{"repo":"org/app","pr":101,"sha":"abc"},"database":{"enabled":true,"size":"small"}}`,
		`{"owner":{"type":"agent","id":"ci"},"image":"app","taskId":"example"}`,
		`{"owner":{"type":"human","id":"cli"},"image":"app","repo":"org/app","pr":7,"db":true}`,
	} {
		var p PreviewEnvironment
		if err := json.Unmarshal([]byte(wire), &p.Spec); err != nil {
			t.Fatal(err)
		}
		kinds, _, err := s.ObjectKinds(&p)
		if err != nil || len(kinds) != 1 || kinds[0].GroupVersion().String() != Version || kinds[0].Kind != "PreviewEnvironment" {
			t.Fatal(kinds, err)
		}
		if p.Spec.TaskID == "" && p.Spec.Source.PR == 0 && p.Spec.PR == 0 {
			t.Fatal("lost identity")
		}
		p.Spec.Env = []Variable{{Name: "NAME", Value: "original"}}
		p.Labels = map[string]string{"test": "original"}
		p.Status.Conditions = []m.Condition{{Type: "Ready"}}
		next := m.NewTime(time.Unix(30, 0))
		p.Status.NextRetry = &next
		list := PreviewEnvironmentList{Items: []PreviewEnvironment{p}}
		q := &list.DeepCopyObject().(*PreviewEnvironmentList).Items[0]
		q.Labels["test"] = "copy"
		q.Status.Conditions[0].Type = "copy"
		q.Spec.Env[0].Value = "copy"
		q.Status.NextRetry.Time = time.Unix(60, 0)
		if p.Labels["test"] != "original" || p.Status.Conditions[0].Type != "Ready" || p.Status.NextRetry.Unix() != 30 || p.Spec.Env[0].Value != "original" {
			t.Fatal("mutable fields alias cache")
		}
	}
}
