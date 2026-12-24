// Package controller reconciles a preview and its disposable resources.
package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	api "github.com/ohanyere/preview-envs/api/v1alpha1"
	"github.com/ohanyere/preview-envs/internal/reaper"
	"github.com/ohanyere/preview-envs/internal/render"
	"github.com/prometheus/client_golang/prometheus"
	a "k8s.io/api/apps/v1"
	v "k8s.io/api/core/v1"
	kerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	m "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const finalizer = api.Prefix + "preview-cleanup"
const maxRetries = 4

// Reconciler maintains the resources owned by preview requests.
type Reconciler struct {
	client.Client
	Domain            string
	Limit             int
	Now               func() time.Time
	Recorder          events.EventRecorder
	count             *prometheus.GaugeVec
	duration          prometheus.Histogram
	expired, rejected prometheus.Counter
}

// Metrics registers preview controller metrics.
func (r *Reconciler) Metrics(reg prometheus.Registerer) error {
	r.count = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "preview_envs", Help: "Current previews by phase and owner type."}, []string{"phase", "owner_type"})
	r.duration = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "preview_create_duration_seconds", Help: "Time until first readiness.", Buckets: []float64{1, 5, 10, 30, 60, 90, 120, 300}})
	r.expired = prometheus.NewCounter(prometheus.CounterOpts{Name: "preview_expired_total", Help: "Expiry deletes."})
	r.rejected = prometheus.NewCounter(prometheus.CounterOpts{Name: "preview_quota_rejections_total", Help: "Owner limit rejections."})
	for _, c := range []prometheus.Collector{r.count, r.duration, r.expired, r.rejected} {
		if err := reg.Register(c); err != nil {
			return err
		}
	}
	return nil
}

// Reconcile brings one preview closer to its desired state.
func (r *Reconciler) Reconcile(ctx context.Context, key ctrl.Request) (ctrl.Result, error) {
	var list api.PreviewEnvironmentList
	if err := r.List(ctx, &list); err != nil {
		return ctrl.Result{}, fmt.Errorf("list previews: %w", err)
	}
	r.count.Reset()
	var p *api.PreviewEnvironment
	for i := range list.Items {
		x := &list.Items[i]
		phase := x.Status.Phase
		if phase == "" {
			phase = "Pending"
		}
		r.count.WithLabelValues(phase, x.Spec.Owner.Type).Inc()
		if x.Name == key.Name {
			p = x
		}
	}
	if p == nil {
		return ctrl.Result{}, nil
	}
	old := p.DeepCopy().Status
	now := r.Now()
	set := func(phase, reason, msg string) {
		p.Status.Phase = phase
		p.Status.ObservedGeneration = p.Generation
		state := m.ConditionFalse
		if phase == "Ready" {
			state = m.ConditionTrue
		}
		meta.SetStatusCondition(&p.Status.Conditions, m.Condition{Type: "Ready", Status: state, Reason: reason, Message: msg, ObservedGeneration: p.Generation, LastTransitionTime: m.NewTime(now)})
	}
	ttl, err := time.ParseDuration(p.Spec.TTL)
	deleting := !p.DeletionTimestamp.IsZero()
	if err != nil || ttl <= 0 {
		if !deleting {
			return ctrl.Result{}, errors.New("invalid TTL")
		}
		ttl = 0
	}
	p.Status.ExpiresAt = m.NewTime(p.CreationTimestamp.Add(ttl).UTC().Truncate(time.Second))
	remaining := p.Status.ExpiresAt.Sub(now)
	delay := min(reaper.Interval, remaining)
	reserved := controllerutil.ContainsFinalizer(p, finalizer)
	if deleting && !reserved {
		return ctrl.Result{}, nil
	}
	if !deleting && remaining <= 0 {
		if err := reaper.Delete(ctx, r.Client, p); err != nil {
			return ctrl.Result{}, err
		}
		r.expired.Inc()
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	var cause error
	switch {
	case deleting:
		delay = time.Second
		var done bool
		done, cause = r.cleanup(ctx, p, true)
		if done && cause == nil {
			before := p.DeepCopy()
			controllerutil.RemoveFinalizer(p, finalizer)
			return ctrl.Result{}, r.Patch(ctx, p, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
		}
		set("Expiring", "CleaningUp", "Waiting for workloads, database and namespace")
		if cause != nil {
			set("Expiring", "CleanupFailed", "Cleanup blocked. Check UID, database finalizers and permissions")
		}
	case !reserved:
		// One leader and one worker. The finalizer is the durable quota reservation.
		used := 0
		for i := range list.Items {
			x := &list.Items[i]
			if x.Spec.Owner == p.Spec.Owner && controllerutil.ContainsFinalizer(x, finalizer) {
				used++
			}
		}
		if used >= r.Limit {
			set("Failed", "OwnerLimitExceeded", fmt.Sprintf("Owner limit of %d reached", r.Limit))
		} else {
			before := p.DeepCopy()
			controllerutil.AddFinalizer(p, finalizer)
			if err := r.Patch(ctx, p, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
	default:
		p.Status.Namespace = render.Name(p.Spec)
		p.Status.URL = "http://" + p.Status.Namespace + "." + r.Domain
		if old.ObservedGeneration != p.Generation {
			p.Status.RetryCount = 0
			p.Status.NextRetry = nil
		}
		var phase, reason, msg string
		phase, reason, msg, delay, cause = r.provision(ctx, p, now)
		if cause != nil {
			phase = "Failed"
			msg = "Reconciliation blocked. Check resource ownership, configuration and permissions"
		}
		set(phase, reason, msg)
		if phase == "Ready" {
			p.Status.ReadyOnce = true
		}
		delay = min(delay, remaining)
	}
	if old.ExpiresAt.Equal(&p.Status.ExpiresAt) {
		p.Status.ExpiresAt = old.ExpiresAt
	}
	if !reflect.DeepEqual(old, p.Status) {
		if err := r.Status().Update(ctx, p); err != nil {
			return ctrl.Result{}, fmt.Errorf("publish status: %w", err)
		}
		cond := meta.FindStatusCondition(p.Status.Conditions, "Ready")
		if cond.Reason == "OwnerLimitExceeded" && old.Phase != "Failed" {
			r.rejected.Inc()
		}
		if p.Status.Phase == "Ready" && !old.ReadyOnce {
			r.duration.Observe(now.Sub(p.CreationTimestamp.Time).Seconds())
		}
		slog.InfoContext(ctx, "preview status", "component", "controller", "request_id", string(p.UID), "phase", p.Status.Phase, "reason", cond.Reason)
		typ := v.EventTypeNormal
		if p.Status.Phase == "Failed" || cause != nil {
			typ = v.EventTypeWarning
		}
		r.Recorder.Eventf(p, nil, typ, cond.Reason, "Reconcile", "%s", cond.Message)
	}
	if cause != nil {
		// API errors may contain admission payloads, including application values.
		return ctrl.Result{RequeueAfter: min(delay, 5*time.Second)}, nil
	}
	return ctrl.Result{RequeueAfter: delay}, nil
}

// Create is exclusive. Subsequent applies include the observed UID to fence replacements.
func (r *Reconciler) apply(ctx context.Context, obj client.Object) error {
	live := reflect.New(reflect.TypeOf(obj).Elem()).Interface().(client.Object)
	err := r.Get(ctx, client.ObjectKeyFromObject(obj), live)
	if kerr.IsNotFound(err) {
		return r.Create(ctx, obj, client.FieldOwner("preview-envs"))
	}
	if err != nil {
		return err
	}
	if live.GetLabels()[render.UID] != obj.GetLabels()[render.UID] || live.GetDeletionTimestamp() != nil {
		return errors.New("ownership mismatch or terminating")
	}
	gvk, err := r.GroupVersionKindFor(obj)
	if err != nil {
		return err
	}
	obj.GetObjectKind().SetGroupVersionKind(gvk)
	obj.SetUID(live.GetUID())
	obj.SetResourceVersion(live.GetResourceVersion())
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	return r.Patch(ctx, obj, client.RawPatch(types.ApplyPatchType, data), client.FieldOwner("preview-envs"), client.ForceOwnership)
}

func (r *Reconciler) provision(ctx context.Context, p *api.PreviewEnvironment, now time.Time) (string, string, string, time.Duration, error) {
	fail := func(reason string, err error) (string, string, string, time.Duration, error) {
		return "Failed", reason, "", 5 * time.Second, err
	}
	ns := render.Namespace(p)
	if err := r.apply(ctx, ns); err != nil {
		return fail("NamespaceConflict", err)
	}
	p.Status.NamespaceUID = string(ns.UID)
	enabled := p.Spec.Database.Enabled || p.Spec.DB
	if !enabled && ns.Annotations[dbMark] == "true" {
		done, err := r.cleanup(ctx, p, false)
		if err != nil {
			return fail("CleanupFailed", err)
		}
		if !done {
			return "Pending", "RemovingDatabase", "Waiting for database cleanup", time.Second, nil
		}
	}
	base, err := render.Baseline(p, nil)
	if err != nil {
		return fail("InvalidResources", err)
	}
	for i, o := range base {
		if enabled && i == 1 {
			continue
		}
		if err := r.apply(ctx, o); err != nil {
			return fail("BaselineFailed", err)
		}
	}
	secret := ""
	if enabled {
		if ns.Annotations[dbMark] != "true" {
			if _, err := r.RESTMapper().RESTMapping(request(p).GroupVersionKind().GroupKind(), "v1alpha1"); err != nil {
				return fail("DatabaseUnavailable", err)
			}
			before := ns.DeepCopy()
			ns.Annotations[dbMark] = "true"
			if err := r.Patch(ctx, ns, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
				return fail("NamespaceConflict", err)
			}
		}
		name, rule, err := r.database(ctx, p, false)
		if err != nil {
			return fail("DatabaseFailed", err)
		}
		if name == "" {
			return "Pending", "DatabasePending", "Waiting for database credentials", 2 * time.Second, nil
		}
		secret = name
		base, err = render.Baseline(p, rule)
		if err != nil {
			return fail("InvalidResources", err)
		}
		if err := r.apply(ctx, base[1]); err != nil {
			return fail("NetworkPolicyFailed", err)
		}
	}
	if p.Status.RetryCount >= maxRetries {
		if cond := meta.FindStatusCondition(p.Status.Conditions, "Ready"); cond != nil {
			return "Failed", cond.Reason, cond.Message, p.Status.ExpiresAt.Sub(now), nil
		}
	}
	if next := p.Status.NextRetry; next != nil && now.Before(next.Time) {
		cond := meta.FindStatusCondition(p.Status.Conditions, "Ready")
		if cond != nil {
			return "Failed", cond.Reason, cond.Message, next.Sub(now), nil
		}
	}
	app := render.App(p, r.Domain, secret)
	for _, o := range app {
		if err := r.apply(ctx, o); err != nil {
			return fail("WorkloadFailed", err)
		}
	}
	d := app[2].(*a.Deployment)
	if d.Status.ObservedGeneration >= d.Generation && d.Status.UpdatedReplicas == 1 && d.Status.AvailableReplicas == 1 && d.Status.Replicas == 1 {
		p.Status.NextRetry = nil
		return "Ready", "Available", "Deployment available", reaper.Interval, nil
	}
	var pods v.PodList
	if err := r.List(ctx, &pods, client.InNamespace(ns.Name), client.MatchingLabels(d.Spec.Selector.MatchLabels)); err != nil {
		return fail("PodReadFailed", err)
	}
	for _, pod := range pods.Items {
		for _, c := range pod.Status.ContainerStatuses {
			w := c.State.Waiting
			if w == nil || pod.DeletionTimestamp != nil || len(pod.Spec.Containers) == 0 || pod.Spec.Containers[0].Image != p.Spec.Image {
				continue
			}
			switch w.Reason {
			case "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "ErrImageNeverPull":
				p.Status.RetryCount++
				wait := time.Second * (1 << p.Status.RetryCount)
				next := m.NewTime(now.Add(wait).Truncate(time.Second))
				p.Status.NextRetry = &next
				msg := fmt.Sprintf("%s (attempt %d/%d)", w.Reason, p.Status.RetryCount, maxRetries)
				if p.Status.RetryCount == maxRetries {
					zero := int32(0)
					d.Spec.Replicas = &zero
					if err := r.Update(ctx, d); err != nil {
						p.Status.RetryCount--
						return fail("SuspendFailed", err)
					}
					p.Status.NextRetry = nil
					msg += ". Suspended until spec update"
				}
				return "Failed", w.Reason, msg, wait, nil
			}
		}
	}
	return "Pending", "Deploying", "Waiting for a ready application pod", 2 * time.Second, nil
}

func (r *Reconciler) cleanup(ctx context.Context, p *api.PreviewEnvironment, removeNS bool) (bool, error) {
	var ns v.Namespace
	err := r.Get(ctx, client.ObjectKey{Name: render.Name(p.Spec)}, &ns)
	if kerr.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if ns.Labels[render.UID] != string(p.UID) || (p.Status.NamespaceUID != "" && p.Status.NamespaceUID != string(ns.UID)) {
		if p.Status.NamespaceUID == "" {
			return true, nil
		}
		return false, errors.New("preview UID mismatch")
	}
	var dep a.Deployment
	err = r.Get(ctx, client.ObjectKey{Namespace: ns.Name, Name: "app"}, &dep)
	if err == nil {
		if dep.Labels[render.UID] != string(p.UID) {
			return false, errors.New("foreign deployment")
		}
		if dep.DeletionTimestamp == nil {
			return false, r.Delete(ctx, &dep, client.PropagationPolicy(m.DeletePropagationForeground), client.Preconditions{UID: &dep.UID})
		}
		return false, nil
	}
	if !kerr.IsNotFound(err) {
		return false, err
	}
	var pods v.PodList
	if err := r.List(ctx, &pods, client.InNamespace(ns.Name), client.MatchingLabels{render.UID: string(p.UID)}); err != nil || len(pods.Items) > 0 {
		return false, err
	}
	if ns.Annotations[dbMark] == "true" {
		result, _, err := r.database(ctx, p, true)
		if err != nil || result != "gone" {
			return false, err
		}
		if !removeNS {
			before := ns.DeepCopy()
			delete(ns.Annotations, dbMark)
			return true, r.Patch(ctx, &ns, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
		}
	}
	if !removeNS {
		return true, nil
	}
	if err := r.checkNamespaceEmpty(ctx, ns.Name); err != nil {
		return false, err
	}
	if ns.DeletionTimestamp != nil {
		return false, nil
	}
	return false, reaper.Delete(ctx, r.Client, &ns)
}
