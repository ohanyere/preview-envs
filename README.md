# preview-envs

A Kubernetes controller that gives each pull request or agent task an isolated, self-cleaning environment.

## Motivation

Teams share a contended staging environment. One change can replace another during review, and stale workloads linger after a PR closes.

## Features

Apply one cluster-scoped request with an image that CI has already published.

```sh
kubectl apply -f examples/pr.yaml
```

The controller provisions `pr-demo-17` and reports `http://pr-demo-17.localtest.me` when the Deployment becomes available. This URL is the expected route. A live transcript is pending. The local name check produced this [output](docs/evidence/naming-recheck.txt).

```text
=== RUN   TestDNSName
--- PASS: TestDNSName (0.00s)
PASS
```

## Architecture and trade-offs

The controller reconciles each cluster-scoped `PreviewEnvironment` into a namespace with resource quotas, default limits, network policies, a Deployment, Service and Ingress. An optional DatabaseRequest delegates database provisioning. A reaper expires old requests and the finalizer checks ownership before deletion. Namespace isolation reduces resource overhead but depends on the cluster network plugin and does not isolate the kernel.

## Quick start

For a local compile and unit check, install Go 1.25.5 or newer and run `make build test`. For a disposable cluster demo, install kind, Docker and kubectl. Supply compatible local CNI and ingress-nginx manifests. The CNI must enforce ingress and egress NetworkPolicy. Use a fresh shell and a new cluster name.

```sh
export KUBECONFIG="$(mktemp -d)/config"
kind create cluster --name preview-demo --config - <<'YAML'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  disableDefaultCNI: true
nodes:
- role: control-plane
  labels:
    ingress-ready: "true"
YAML
kubectl apply -f "$CNI_MANIFEST"
kubectl wait nodes --all --for=condition=Ready --timeout=180s
kubectl apply -f "$INGRESS_MANIFEST"
kubectl -n ingress-nginx rollout status deployment/ingress-nginx-controller
docker build -t preview-envs:dev .
kind load docker-image preview-envs:dev --name preview-demo
kubectl apply -f config/crd.yaml
kubectl wait crd/previewenvironments.platform.ohanyere.cv --for=condition=Established
kubectl apply -f config/manager.yaml
kubectl apply -f examples/pr.yaml
kubectl wait previewenvironment/demo --for=condition=Ready --timeout=90s
kubectl get previewenvironment demo
```

The local wildcard domain resolves to loopback. In another terminal using the same disposable kubeconfig, run `kubectl -n ingress-nginx port-forward svc/ingress-nginx-controller 8081:80`. Visit `http://pr-demo-17.localtest.me:8081`. For the reported URL without a port, route wildcard DNS to an ingress listening on port 80.

```sh
kubectl delete previewenvironment demo
kubectl -n preview-system exec deploy/manager -- /manager audit
kind delete cluster --name preview-demo
```

## Usage

Copy [preview-up.yml](examples/workflows/preview-up.yml) and [preview-down.yml](examples/workflows/preview-down.yml) into your repository's `.github/workflows`. Gate the up job on your existing image publication job. Set `PREVIEW_IMAGE` to the image repository without a tag, publish the PR head SHA as the tag, and set `PREVIEW_PORT` if it differs from 8080. Use a protected GitHub environment named `previews`. Store a dedicated kubeconfig in its `PREVIEW_KUBECONFIG` secret with get, list, watch, create, patch and delete on previewenvironments. Restrict write access to trusted automation. Owner labels are claims from that automation. Fork PRs are skipped.

Open and synchronize apply the same CR. Closing deletes it immediately. The TTL is measured from initial creation. Increase `spec.ttl` to extend it. Reopening after cleanup creates a fresh UID. Use [task.yaml](examples/task.yaml) for agents. Remove its database field if db-provisioner is unavailable.

| Setting | Default | Meaning |
|---|---|---|
| `--base-domain` / `BASE_DOMAIN` | `localtest.me` | Wildcard DNS suffix |
| `--max-envs-per-owner` / `MAX_ENVS_PER_OWNER` | 5 | Slots per owner type and ID |
| `spec.resources` | 500m, 512Mi | Namespace budget and container defaults |
| `spec.ttl` | 24h | Go duration of at least one second |

Flags take precedence. The namespace and DNS label come from the lowercased repo and PR or task ID. Long names include a stable hash. Use unique names after normalization. The owner and PR or task identity are immutable. For platformctl, map the PreviewEnvironment fields `repo`, `pr`, `image`, `ttl`, `db` to those same flat keys with scope `Cluster`. Prefer nested `source` and `database` in YAML.

The namespace denies all traffic by default. The app permits ingress from `ingress-nginx` on the application port and TCP/UDP 53 to CoreDNS pods labeled `k8s-app=kube-dns` in `kube-system`. It uses the nginx IngressClass. Keep those namespaces trusted. Each preview is a single replica with Recreate updates to stay within budget.

With `database.enabled`, install the real namespaced DatabaseRequest API and controller. Configure team quota for the owner ID. The request uses PostgreSQL 16, size small by default and seven daily backups. Set the admin endpoint to a qualified Kubernetes Service with selectors, or a fixed database IP. The policy allows its backend pods and target port or one exact IP and TCP port. Validate post-DNAT behavior with your CNI. The application receives `DATABASE_URL`, `DB_USERNAME`, `DB_PASSWORD`, `DB_HOST`, `DB_PORT` and `DB_DATABASE` via Secret references. These keys override matching plain env names. Never put credentials in the CR.

## How it behaves when things fail

- A leader and one reconcile worker reserve slots by writing finalizers before provisioning. An excess CR reports `OwnerLimitExceeded` and is reconsidered when capacity returns.
- Expiry is scheduled from creation plus TTL. Deletes use resource version and UID checks. The finalizer stops the Deployment, waits for pods, deletes only the confirmed disposable request, waits for database cleanup, then removes the namespace. A restart resumes at the first remaining resource. Foreign namespaces are never adopted. Cleanup conflicts surface in conditions and retry. Inspect `kubectl describe previewenvironment NAME`.
- The audit command prints preview namespaces whose name and UID fail to match a live CR and exits nonzero. Inspect any orphan manually. It cannot safely infer permission to delete unrelated resources.
- To demonstrate pull failure on the demo, run `kubectl patch previewenvironment demo --type merge -p '{"spec":{"image":"invalid.invalid/preview:missing"}}'`. Watch `kubectl get previewenvironment demo -w -o yaml`. Four failed observations with exponential backoff suspend the Deployment. Restore the image with `kubectl patch previewenvironment demo --type merge -p '{"spec":{"image":"nginx:alpine"}}'`.
- The manager emits structured JSON and CR Events. Port 8080 serves `/healthz`, `/readyz` and `/metrics`. Scrape `preview_envs{phase,owner_type}`, `preview_create_duration_seconds`, `preview_expired_total` and `preview_quota_rejections_total`.

## Results

On Linux amd64 with Go 1.25.5 and GOMAXPROCS=2, `go test -v -p 1 ./api/...` reported [0.705s](docs/evidence/api.txt). The [name test](docs/evidence/naming-recheck.txt) used `go test -p 1 -v internal/render/name.go internal/render/name_test.go`. These are unit results.

## Limitations

No cloud cost tooling, service mesh, cross-environment seeding, UI or application image builds.

## Testing

Run `make lint test build` with Go and golangci-lint v2. The separate `make e2e` suite requires a disposable kind cluster setup with `CNI_MANIFEST`, `INGRESS_MANIFEST` and `DB_SETUP`. Live isolation, routing and expiry remain unverified.
