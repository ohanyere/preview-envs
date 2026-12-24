package controller

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	api "github.com/ohanyere/preview-envs/api/v1alpha1"
	"github.com/ohanyere/preview-envs/internal/reaper"
	"github.com/ohanyere/preview-envs/internal/render"
	v "k8s.io/api/core/v1"
	n "k8s.io/api/networking/v1"
	kerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	m "k8s.io/apimachinery/pkg/apis/meta/v1"
	u "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const confirm = api.Prefix + "confirm-delete"
const dbMark = api.Prefix + "database"

func request(p *api.PreviewEnvironment) *u.Unstructured {
	size := p.Spec.Database.Size
	if size == "" {
		size = "small"
	}
	id := sha256.Sum256([]byte(p.UID))
	db := &u.Unstructured{Object: map[string]any{
		"apiVersion": api.Version, "kind": "DatabaseRequest",
		"spec": map[string]any{"name": fmt.Sprintf("preview-%x", id[:16]), "team": p.Spec.Owner.ID, "version": "16", "size": size, "deletionPolicy": "delete",
			"backup": map[string]any{"schedule": "0 2 * * *", "retentionDays": int64(7)},
			"owner":  map[string]any{"type": p.Spec.Owner.Type, "id": p.Spec.Owner.ID}},
	}}
	meta := render.Metadata(p, "preview")
	db.SetNamespace(meta.Namespace)
	db.SetName(meta.Name)
	db.SetLabels(meta.Labels)
	db.SetAnnotations(map[string]string{confirm: "true"})
	db.SetOwnerReferences([]m.OwnerReference{*m.NewControllerRef(p, schema.FromAPIVersionAndKind(api.Version, "PreviewEnvironment"))})
	return db
}

func field(o *u.Unstructured, path ...string) string {
	val, _, _ := u.NestedString(o.Object, path...)
	return val
}

func (r *Reconciler) database(ctx context.Context, p *api.PreviewEnvironment, remove bool) (string, *n.NetworkPolicyEgressRule, error) {
	want := request(p)
	db := &u.Unstructured{}
	db.SetGroupVersionKind(want.GroupVersionKind())
	err := r.Get(ctx, client.ObjectKeyFromObject(want), db)
	if kerr.IsNotFound(err) {
		if remove {
			return "gone", nil, nil
		}
		return "", nil, r.Create(ctx, want)
	}
	if err != nil {
		return "", nil, err
	}
	if !m.IsControlledBy(db, p) || db.GetLabels()[render.UID] != string(p.UID) || db.GetAnnotations()[confirm] != "true" || field(db, "spec", "deletionPolicy") != "delete" || field(db, "spec", "name") != field(want, "spec", "name") || field(db, "spec", "owner", "id") != p.Spec.Owner.ID || field(db, "spec", "owner", "type") != p.Spec.Owner.Type {
		return "", nil, errors.New("foreign or retained database")
	}
	if db.GetDeletionTimestamp() != nil {
		return "", nil, nil
	}
	if remove {
		return "", nil, reaper.Delete(ctx, r.Client, db)
	}
	if field(db, "spec", "size") != field(want, "spec", "size") {
		if err := u.SetNestedField(db.Object, field(want, "spec", "size"), "spec", "size"); err != nil {
			return "", nil, err
		}
		return "", nil, r.Update(ctx, db)
	}
	phase := field(db, "status", "phase")
	if phase == "Failed" {
		return "", nil, errors.New("database request failed")
	}
	if phase != "Ready" {
		return "", nil, nil
	}
	name := field(db, "status", "credentialsSecretRef", "name")
	if name == "" {
		return "", nil, errors.New("missing credential reference")
	}
	// Read metadata only. Never copy Secret data into controller memory or status.
	secret := &m.PartialObjectMetadata{}
	secret.SetGroupVersionKind(v.SchemeGroupVersion.WithKind("Secret"))
	if err := r.Get(ctx, client.ObjectKey{Namespace: db.GetNamespace(), Name: name}, secret); err != nil {
		return "", nil, err
	}
	if secret.Annotations[api.Prefix+"db-request"] != db.GetNamespace()+"/"+db.GetName() || secret.Labels[api.Prefix+"rotatable"] != "postgres" {
		return "", nil, errors.New("unrelated secret")
	}
	rule, err := r.destination(ctx, field(db, "status", "endpoint"))
	return name, rule, err
}

// Resolve Service endpoints to the actual backend pods and port (post-DNAT).
func (r *Reconciler) destination(ctx context.Context, endpoint string) (*n.NetworkPolicyEgressRule, error) {
	addr, _, _ := strings.Cut(endpoint, "/")
	host, port, err := net.SplitHostPort(addr)
	num, e := strconv.ParseUint(port, 10, 16)
	if err != nil || e != nil || num == 0 {
		return nil, errors.New("invalid database endpoint")
	}
	if ip, e := netip.ParseAddr(host); e == nil {
		rule := render.Egress(n.NetworkPolicyPeer{IPBlock: &n.IPBlock{CIDR: netip.PrefixFrom(ip, ip.BitLen()).String()}}, int32(num))
		return &rule, nil
	}
	parts := strings.Split(strings.TrimSuffix(host, "."), ".")
	if len(parts) < 2 || len(parts) > 2 && parts[2] != "svc" {
		return nil, errors.New("expected a qualified database Service")
	}
	var svc v.Service
	if err := r.Get(ctx, client.ObjectKey{Namespace: parts[1], Name: parts[0]}, &svc); err != nil {
		return nil, err
	}
	var ns v.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: parts[1]}, &ns); err != nil {
		return nil, err
	}
	if ns.Labels[render.Preview] == "true" || len(svc.Spec.Selector) == 0 {
		return nil, errors.New("unsafe database destination")
	}
	for _, sp := range svc.Spec.Ports {
		if sp.Port == int32(num) && sp.Protocol == v.ProtocolTCP {
			rule := render.Egress(render.Peer(parts[1], svc.Spec.Selector), sp.Port)
			if sp.TargetPort.IntVal != 0 || sp.TargetPort.StrVal != "" {
				rule.Ports[0].Port = &sp.TargetPort
			}
			return &rule, nil
		}
	}
	return nil, errors.New("database port not served")
}

// Namespace deletion cascades to every request, even one created by another owner.
func (r *Reconciler) checkNamespaceEmpty(ctx context.Context, namespace string) error {
	var list u.UnstructuredList
	list.SetGroupVersionKind(schema.FromAPIVersionAndKind(api.Version, "DatabaseRequestList"))
	err := r.List(ctx, &list, client.InNamespace(namespace))
	if meta.IsNoMatchError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(list.Items) > 0 {
		return errors.New("namespace contains other database requests")
	}
	return nil
}
