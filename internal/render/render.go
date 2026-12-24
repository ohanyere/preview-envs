// Package render builds the desired namespace and workload resources.
package render

import (
	"fmt"
	"strings"
	"time"

	api "github.com/ohanyere/preview-envs/api/v1alpha1"
	a "k8s.io/api/apps/v1"
	v "k8s.io/api/core/v1"
	n "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	m "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// UID labels resources with their owning request UID.
const UID = api.Prefix + "preview-uid"

// Preview marks namespaces managed by this controller.
const Preview = api.Prefix + "preview"

// Expiry annotates a namespace with its expiry timestamp.
const Expiry = api.Prefix + "expires-at"

// Name derives a namespace name from the pull request or task.
func Name(s api.Spec) string {
	repo, pr := s.Source.Repo, s.Source.PR
	if s.PR != 0 {
		repo, pr = s.Repo, s.PR
	}
	return dnsName(repo, pr, s.TaskID)
}

// Metadata applies identity and ownership labels to a namespaced object.
func Metadata(p *api.PreviewEnvironment, name string) m.ObjectMeta {
	return m.ObjectMeta{Name: name, Namespace: Name(p.Spec), Labels: map[string]string{UID: string(p.UID), api.Prefix + "owner-type": p.Spec.Owner.Type, api.Prefix + "owner-id": p.Spec.Owner.ID}}
}

// Namespace renders the isolation boundary for a preview.
func Namespace(p *api.PreviewEnvironment) *v.Namespace {
	meta := Metadata(p, Name(p.Spec))
	meta.Namespace = ""
	meta.Labels[Preview] = "true"
	meta.Annotations = map[string]string{Expiry: p.Status.ExpiresAt.UTC().Format(time.RFC3339)}
	return &v.Namespace{ObjectMeta: meta}
}

// Peer selects a namespace and optionally a subset of its pods.
func Peer(ns string, labels map[string]string) n.NetworkPolicyPeer {
	peer := n.NetworkPolicyPeer{NamespaceSelector: &m.LabelSelector{MatchLabels: map[string]string{v.LabelMetadataName: ns}}}
	if labels != nil {
		peer.PodSelector = &m.LabelSelector{MatchLabels: labels}
	}
	return peer
}

func port(proto v.Protocol, num int32) n.NetworkPolicyPort {
	x := intstr.FromInt32(num)
	return n.NetworkPolicyPort{Protocol: &proto, Port: &x}
}

// Egress allows a TCP connection to one destination port.
func Egress(peer n.NetworkPolicyPeer, num int32) n.NetworkPolicyEgressRule {
	return n.NetworkPolicyEgressRule{To: []n.NetworkPolicyPeer{peer}, Ports: []n.NetworkPolicyPort{port(v.ProtocolTCP, num)}}
}

// Baseline renders resource limits and network isolation rules.
func Baseline(p *api.PreviewEnvironment, db *n.NetworkPolicyEgressRule) ([]client.Object, error) {
	cpu, e := resource.ParseQuantity(p.Spec.Resources.CPU)
	if e != nil || cpu.Sign() <= 0 {
		return nil, fmt.Errorf("invalid CPU")
	}
	mem, e := resource.ParseQuantity(p.Spec.Resources.Memory)
	if e != nil || mem.Sign() <= 0 {
		return nil, fmt.Errorf("invalid memory")
	}
	limits := v.ResourceList{v.ResourceCPU: cpu, v.ResourceMemory: mem}
	quota := &v.ResourceQuota{ObjectMeta: Metadata(p, "budget"), Spec: v.ResourceQuotaSpec{Hard: v.ResourceList{v.ResourceLimitsCPU: cpu, v.ResourceLimitsMemory: mem, v.ResourceRequestsCPU: cpu, v.ResourceRequestsMemory: mem}}}
	lr := &v.LimitRange{ObjectMeta: Metadata(p, "defaults"), Spec: v.LimitRangeSpec{Limits: []v.LimitRangeItem{{Type: v.LimitTypeContainer, Default: limits, DefaultRequest: limits, Max: limits}}}}
	deny := &n.NetworkPolicy{ObjectMeta: Metadata(p, "deny"), Spec: n.NetworkPolicySpec{PolicyTypes: []n.PolicyType{n.PolicyTypeIngress, n.PolicyTypeEgress}}}
	dns := Egress(Peer("kube-system", map[string]string{"k8s-app": "kube-dns"}), 53)
	dns.Ports = append(dns.Ports, port(v.ProtocolUDP, 53))
	allow := deny.DeepCopy()
	allow.Name = "app"
	allow.Spec.PodSelector.MatchLabels = selector(p)
	allow.Spec.Ingress = []n.NetworkPolicyIngressRule{{From: []n.NetworkPolicyPeer{Peer("ingress-nginx", nil)}, Ports: []n.NetworkPolicyPort{port(v.ProtocolTCP, p.Spec.Port)}}}
	allow.Spec.Egress = []n.NetworkPolicyEgressRule{dns}
	if db != nil {
		allow.Spec.Egress = append(allow.Spec.Egress, *db)
	}
	return []client.Object{deny, allow, lr, quota}, nil
}

func selector(p *api.PreviewEnvironment) map[string]string {
	return map[string]string{UID: string(p.UID), "app": "preview"}
}

// App renders the application workload and its routing resources.
func App(p *api.PreviewEnvironment, domain, secret string) []client.Object {
	s := p.Spec
	num := s.Port
	meta := Metadata(p, "app")
	one := int32(1)
	off := false
	c := v.Container{Name: "app", Image: s.Image, ImagePullPolicy: v.PullAlways, Ports: []v.ContainerPort{{ContainerPort: num}}, ReadinessProbe: &v.Probe{ProbeHandler: v.ProbeHandler{TCPSocket: &v.TCPSocketAction{Port: intstr.FromInt32(num)}}}}
	for _, e := range s.Env {
		if secret != "" {
			switch e.Name {
			case "DATABASE_URL", "DB_HOST", "DB_PORT", "DB_DATABASE", "DB_USERNAME", "DB_PASSWORD":
				continue
			}
		}
		c.Env = append(c.Env, v.EnvVar{Name: e.Name, Value: e.Value})
	}
	if secret != "" {
		for _, k := range []string{"url", "host", "port", "database", "username", "password"} {
			name := "DB_" + strings.ToUpper(k)
			if k == "url" {
				name = "DATABASE_URL"
			}
			c.Env = append(c.Env, v.EnvVar{Name: name, ValueFrom: &v.EnvVarSource{SecretKeyRef: &v.SecretKeySelector{LocalObjectReference: v.LocalObjectReference{Name: secret}, Key: k}}})
		}
	}
	// Pin the same requests as the LimitRange so resource edits trigger a rollout.
	cpu, cpuErr := resource.ParseQuantity(s.Resources.CPU)
	mem, memErr := resource.ParseQuantity(s.Resources.Memory)
	if cpuErr == nil && memErr == nil {
		limits := v.ResourceList{v.ResourceCPU: cpu, v.ResourceMemory: mem}
		c.Resources = v.ResourceRequirements{Requests: limits, Limits: limits}
	}
	template := v.PodTemplateSpec{
		ObjectMeta: m.ObjectMeta{Labels: selector(p), Annotations: map[string]string{api.Prefix + "sha": s.Source.SHA}},
		Spec:       v.PodSpec{AutomountServiceAccountToken: &off, Containers: []v.Container{c}},
	}
	d := &a.Deployment{ObjectMeta: meta, Spec: a.DeploymentSpec{
		Replicas: &one, Selector: &m.LabelSelector{MatchLabels: selector(p)},
		Strategy: a.DeploymentStrategy{Type: a.RecreateDeploymentStrategyType},
		Template: template,
	}}
	svc := &v.Service{ObjectMeta: Metadata(p, "app"), Spec: v.ServiceSpec{
		Selector: selector(p),
		Ports:    []v.ServicePort{{Port: num, TargetPort: intstr.FromInt32(num)}},
	}}
	path := n.PathTypePrefix
	class := "nginx"
	backend := n.IngressBackend{Service: &n.IngressServiceBackend{Name: "app", Port: n.ServiceBackendPort{Number: num}}}
	http := &n.HTTPIngressRuleValue{Paths: []n.HTTPIngressPath{{Path: "/", PathType: &path, Backend: backend}}}
	ing := &n.Ingress{ObjectMeta: Metadata(p, "app"), Spec: n.IngressSpec{
		IngressClassName: &class,
		Rules:            []n.IngressRule{{Host: meta.Namespace + "." + domain, IngressRuleValue: n.IngressRuleValue{HTTP: http}}},
	}}
	return []client.Object{svc, ing, d}
}
