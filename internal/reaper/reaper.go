// Package reaper implements expiry and read-only orphan detection.
package reaper

import (
	"context"
	"time"

	api "github.com/ohanyere/preview-envs/api/v1alpha1"
	"github.com/ohanyere/preview-envs/internal/render"
	v "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Interval specifies the expiry check cadence.
const Interval = 10 * time.Second

// Delete guards deletion with object identity and version preconditions.
func Delete(ctx context.Context, c client.Client, o client.Object) error {
	uid, rv := o.GetUID(), o.GetResourceVersion()
	return client.IgnoreNotFound(c.Delete(ctx, o, client.Preconditions{UID: &uid, ResourceVersion: &rv}))
}

// Audit lists preview namespaces without a matching live request.
func Audit(ctx context.Context, c client.Reader) ([]string, error) {
	var ns v.NamespaceList
	if err := c.List(ctx, &ns, client.MatchingLabels{render.Preview: "true"}); err != nil {
		return nil, err
	}
	var list api.PreviewEnvironmentList
	if err := c.List(ctx, &list); err != nil {
		return nil, err
	}
	live := map[string]string{}
	for _, p := range list.Items {
		live[string(p.UID)] = render.Name(p.Spec)
	}
	var out []string
	for _, n := range ns.Items {
		if live[n.Labels[render.UID]] != n.Name {
			out = append(out, n.Name)
		}
	}
	return out, nil
}
