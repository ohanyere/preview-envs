package controller

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	api "github.com/ohanyere/preview-envs/api/v1alpha1"
	"github.com/ohanyere/preview-envs/internal/reaper"
	"github.com/ohanyere/preview-envs/internal/render"
	"github.com/prometheus/client_golang/prometheus"
	a "k8s.io/api/apps/v1"
	v "k8s.io/api/core/v1"
	n "k8s.io/api/networking/v1"
	kerr "k8s.io/apimachinery/pkg/api/errors"
	m "k8s.io/apimachinery/pkg/apis/meta/v1"
	u "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func preview(i int) *api.PreviewEnvironment {
	name := fmt.Sprintf("p-%d", i)
	return &api.PreviewEnvironment{ObjectMeta: m.ObjectMeta{Name: name, UID: types.UID(name), Generation: 1, CreationTimestamp: m.NewTime(time.Unix(1000, 0))}, Spec: api.Spec{
		Source: api.Source{Repo: "Org/API", PR: int64(i)}, Owner: api.Owner{Type: "human", ID: "team"}, Image: "example:v1", Port: 8080, TTL: "60s", Resources: api.Resources{CPU: "500m", Memory: "512Mi"}}}
}

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T, objs ...client.Object) (*Reconciler, *time.Time) {
	t.Helper()
	s := runtime.NewScheme()
	api.Register(s)
	require(t, scheme.AddToScheme(s))
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&api.PreviewEnvironment{}).WithObjects(objs...).Build()
	now := time.Unix(1001, 0)
	r := &Reconciler{Client: c, Limit: 5, Domain: "localtest.me", Recorder: events.NewFakeRecorder(100), Now: func() time.Time { return now }}
	require(t, r.Metrics(prometheus.NewRegistry()))
	return r, &now
}

func step(t *testing.T, r *Reconciler, p *api.PreviewEnvironment) {
	t.Helper()
	key := client.ObjectKeyFromObject(p)
	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require(t, err)
	require(t, r.Get(t.Context(), key, p))
}

func TestRender(t *testing.T) {
	p := preview(7)
	for _, tc := range []struct {
		spec api.Spec
		want string
	}{
		{p.Spec, "pr-org-api-7"}, {api.Spec{TaskID: "Fix_A"}, "task-fix-a"}, {api.Spec{Repo: "Org/API", PR: 7}, "pr-org-api-7"},
	} {
		if got := render.Name(tc.spec); got != tc.want {
			t.Fatal(got)
		}
	}
	p.Spec.TaskID = strings.Repeat("a", 80)
	first := render.Name(p.Spec)
	p.Spec.TaskID += "a"
	if len(first) != 63 || first == render.Name(p.Spec) {
		t.Fatal("bad hash suffix")
	}
	p.Spec.TaskID = ""
	base, err := render.Baseline(p, nil)
	require(t, err)
	deny := base[0].(*n.NetworkPolicy).Spec
	allow := base[1].(*n.NetworkPolicy).Spec
	if len(deny.PolicyTypes) != 2 || len(deny.Egress)+len(deny.Ingress) != 0 || len(allow.Egress) != 1 || len(allow.Egress[0].Ports) != 2 || allow.Ingress[0].From[0].NamespaceSelector.MatchLabels[v.LabelMetadataName] != "ingress-nginx" {
		t.Fatal("isolation")
	}
	if base[2].(*v.LimitRange).Spec.Limits[0].Default.Cpu().MilliValue() != 500 || len(base[3].(*v.ResourceQuota).Spec.Hard) != 4 {
		t.Fatal("limits")
	}
	p.Spec.Resources.Memory = "0"
	if _, err := render.Baseline(p, nil); err == nil {
		t.Fatal("invalid budget accepted")
	}
}

func TestOwnerLimit(t *testing.T) {
	var objects []client.Object
	for i := 1; i <= 5; i++ {
		x := preview(i)
		x.Finalizers = []string{finalizer}
		objects = append(objects, x)
	}
	p := preview(6)
	r, _ := setup(t, append(objects, p)...)
	step(t, r, p)
	if p.Status.Phase != "Failed" || p.Status.Conditions[0].Reason != "OwnerLimitExceeded" || len(p.Finalizers) != 0 {
		t.Fatal(p.Status)
	}
	var ns v.NamespaceList
	require(t, r.List(t.Context(), &ns))
	if len(ns.Items) != 0 {
		t.Fatal("created namespace")
	}
}

func TestForeignNamespaceAndAudit(t *testing.T) {
	p := preview(1)
	ns := render.Namespace(p)
	delete(ns.Labels, render.UID)
	r, _ := setup(t, p, ns)
	step(t, r, p)
	step(t, r, p)
	if p.Status.Phase != "Failed" || p.Status.Conditions[0].Reason != "NamespaceConflict" {
		t.Fatal(p.Status)
	}
	names, err := reaper.Audit(t.Context(), r.Client)
	require(t, err)
	if len(names) != 1 || names[0] != ns.Name {
		t.Fatal(names)
	}
	_, err = r.cleanup(t.Context(), p, true)
	require(t, err)
	require(t, r.Get(t.Context(), client.ObjectKeyFromObject(ns), ns))
}

func TestRestartReadyAndExtension(t *testing.T) {
	p := preview(1)
	r, now := setup(t, p)
	step(t, r, p)
	step(t, r, p)
	if p.Status.Phase != "Pending" {
		t.Fatal(p.Status)
	}
	var d a.Deployment
	require(t, r.Get(t.Context(), client.ObjectKey{Namespace: p.Status.Namespace, Name: "app"}, &d))
	d.Status = a.DeploymentStatus{ObservedGeneration: d.Generation, UpdatedReplicas: 1, AvailableReplicas: 1, Replicas: 1}
	require(t, r.Status().Update(t.Context(), &d))
	r2, _ := setup(t)
	r2.Client = r.Client
	r2.Now = r.Now
	p.Spec.TTL = "2m"
	require(t, r.Update(t.Context(), p))
	*now = now.Add(time.Minute)
	step(t, r2, p)
	if p.Status.Phase != "Ready" || p.Status.URL != "http://pr-org-api-1.localtest.me" || p.Status.ExpiresAt.Unix() != 1120 {
		t.Fatal(p.Status)
	}
	var ns v.NamespaceList
	require(t, r.List(t.Context(), &ns))
	if len(ns.Items) != 1 || ns.Items[0].Annotations[render.Expiry] != p.Status.ExpiresAt.UTC().Format(time.RFC3339) {
		t.Fatal("extension")
	}
	*now = now.Add(time.Minute)
	step(t, r2, p)
	if p.DeletionTimestamp == nil {
		t.Fatal("not expired")
	}
}

func TestPullBackoffAndLogRedaction(t *testing.T) {
	const canary = "fixture-password-9z"
	var logs bytes.Buffer
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	p := preview(1)
	p.Spec.Env = []api.Variable{{Name: "TEST", Value: canary}}
	d := render.App(p, "localtest.me", "")[2].(*a.Deployment)
	pod := &v.Pod{ObjectMeta: m.ObjectMeta{Name: "app-test", Namespace: d.Namespace, Labels: d.Spec.Selector.MatchLabels}, Spec: d.Spec.Template.Spec, Status: v.PodStatus{ContainerStatuses: []v.ContainerStatus{{Image: p.Spec.Image, State: v.ContainerState{Waiting: &v.ContainerStateWaiting{Reason: "ErrImagePull", Message: canary}}}}}}
	r, now := setup(t, p, pod)
	step(t, r, p)
	for i := 1; i <= maxRetries; i++ {
		step(t, r, p)
		step(t, r, p)
		if p.Status.RetryCount != i || p.Status.Conditions[0].Reason != "ErrImagePull" {
			t.Fatal(p.Status)
		}
		*now = now.Add(time.Second * (1 << i))
	}
	require(t, r.Get(t.Context(), client.ObjectKeyFromObject(d), d))
	if *d.Spec.Replicas != 0 || p.Status.Phase != "Failed" {
		t.Fatal("retries continued")
	}
	if logs.Len() == 0 || strings.Contains(logs.String(), canary) || strings.Contains(fmt.Sprint(p.Status), canary) {
		t.Fatal("log redaction failed")
	}
}

func TestDatabase(t *testing.T) {
	p := preview(8)
	p.Spec.Database.Enabled = true
	db := request(p)
	if !m.IsControlledBy(db, p) || field(db, "spec", "deletionPolicy") != "delete" || db.GetAnnotations()[confirm] != "true" {
		t.Fatal("ownership")
	}
	ns := render.Namespace(p)
	ns.Annotations[dbMark] = "true"
	db.SetFinalizers([]string{"example.org/wait"})
	r, _ := setup(t, ns, db)
	for _, endpoint := range []string{"bad", "10.1.2.3:0/db", "unqualified:5432/db"} {
		if _, err := r.destination(t.Context(), endpoint); err == nil {
			t.Fatal(endpoint)
		}
	}
	rule, err := r.destination(t.Context(), "10.1.2.3:5432/db")
	require(t, err)
	if rule.To[0].IPBlock.CIDR != "10.1.2.3/32" || rule.Ports[0].Port.IntVal != 5432 {
		t.Fatal(rule)
	}
	app := render.App(p, "localtest.me", "creds")[2].(*a.Deployment)
	if app.Spec.Template.Spec.Containers[0].Env[0].ValueFrom.SecretKeyRef.Name != "creds" {
		t.Fatal("secret ref")
	}
	for range 2 {
		done, err := r.cleanup(t.Context(), p, true)
		require(t, err)
		if done {
			t.Fatal("ignored DB finalizer")
		}
		require(t, r.Get(t.Context(), client.ObjectKeyFromObject(ns), ns))
	}
	require(t, r.Get(t.Context(), client.ObjectKeyFromObject(db), db))
	if db.GetDeletionTimestamp() == nil {
		t.Fatal("database not deleting")
	}
	db.SetFinalizers(nil)
	require(t, r.Update(t.Context(), db))
	_, err = r.cleanup(t.Context(), p, true)
	require(t, err)
	if !kerr.IsNotFound(r.Get(t.Context(), client.ObjectKeyFromObject(ns), ns)) {
		t.Fatal("namespace retained")
	}
}

func TestRetainedDatabaseGuard(t *testing.T) {
	p := preview(8)
	db := request(p)
	require(t, u.SetNestedField(db.Object, "retain", "spec", "deletionPolicy"))
	r, _ := setup(t, db)
	if _, _, err := r.database(t.Context(), p, true); err == nil {
		t.Fatal("deleted retained request")
	}
	require(t, r.Get(t.Context(), client.ObjectKeyFromObject(db), db))
}
