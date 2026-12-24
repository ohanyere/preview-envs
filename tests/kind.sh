#!/usr/bin/env bash
set -euo pipefail
: "${CNI_MANIFEST:?provide a policy-enforcing CNI manifest for kind}"
: "${INGRESS_MANIFEST:?provide an ingress-nginx manifest for kind}"
tmp=$(mktemp -d)
cluster="preview-${tmp##*.}"
cluster=${cluster,,}
export KUBECONFIG="$tmp/kubeconfig"
cat >"$tmp/kind.yaml" <<YAML
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  disableDefaultCNI: true
nodes:
- role: control-plane
  labels:
    ingress-ready: "true"
YAML
kind create cluster --name "$cluster" --config "$tmp/kind.yaml" --kubeconfig "$KUBECONFIG"
trap 'kind delete cluster --name "$cluster" --kubeconfig "$KUBECONFIG"; rm -rf "$tmp"' EXIT
k(){ kubectl --context "kind-$cluster" --request-timeout=160s "$@"; }
k apply -f "$CNI_MANIFEST"
k wait nodes --all --for=condition=Ready --timeout=180s
k apply -f "$INGRESS_MANIFEST"
k -n ingress-nginx rollout status deploy/ingress-nginx-controller --timeout=180s
k -n ingress-nginx run probe --image=curlimages/curl:8.12.1 --restart=Never --command -- tail -f /dev/null
k -n ingress-nginx wait pod/probe --for=condition=Ready --timeout=90s
docker build -t preview-envs:dev .
kind load docker-image preview-envs:dev --name "$cluster"
k apply -f config/crd.yaml
k wait crd/previewenvironments.platform.ohanyere.cv --for=condition=Established
k apply -f config/manager.yaml
manager(){ k -n preview-system rollout status deployment/manager --timeout=120s; }
manager
audit(){ k -n preview-system exec deploy/manager -- /manager audit; }
restart(){
 k -n preview-system delete pod -l app=preview-envs --force --grace-period=0 --wait=true
 manager
}
create(){
 k apply -f - <<YAML
apiVersion: platform.ohanyere.cv/v1alpha1
kind: PreviewEnvironment
metadata: {name: case-$1}
spec:
  owner: {type: human, id: "$2"}
  source: {repo: checks, pr: $1, sha: "v1"}
  image: ${4:-nginx:alpine}
  port: ${5:-80}
  ttl: ${3:-1h}
  resources: {cpu: 100m, memory: 128Mi}
  database: {enabled: ${6:-false}, size: small}
YAML
}
ready(){
 k wait previewenvironment/case-"$1" --for=condition=Ready --timeout=90s
 [[ $(k get previewenvironment case-"$1" -o jsonpath='{.status.url}') == "http://pr-checks-$1.localtest.me" ]]
}
reach(){
 k -n ingress-nginx exec probe -- curl -fsS --retry 5 --retry-all-errors --max-time 4 -H "Host: pr-checks-$1.localtest.me" http://ingress-nginx-controller/identity
}
identity(){
 k -n pr-checks-"$1" exec deployment/app -- sh -c "echo $1 >/usr/share/nginx/html/identity"
 [[ $(reach "$1") == "$1" ]]
}
gone(){
 k wait --for=delete previewenvironment/case-"$1" --timeout=150s
 local namespace
 namespace=$(k get ns "pr-checks-$1" --ignore-not-found -o name)
 [[ -z "$namespace" ]]
 local leftovers
 leftovers=$(k get pods,replicasets,deployments,services,ingresses,networkpolicies,resourcequotas,limitranges,secrets -A -l "platform.ohanyere.cv/preview-uid=$2" -o name)
 [[ -z "$leftovers" ]]
 audit
}
uid(){ k get previewenvironment "case-$1" -o jsonpath='{.metadata.uid}'; }
echo 03-T1
start=$SECONDS
create 1 user
ready 1
echo "Ready in $((SECONDS-start))s"
identity 1
k patch previewenvironment case-1 --type merge -p '{"spec":{"source":{"sha":"v2"},"ttl":"2h"}}'
k wait deployment/app -n pr-checks-1 --for=jsonpath='{.spec.template.metadata.annotations.platform\.ohanyere\.cv/sha}'=v2 --timeout=45s
k -n pr-checks-1 rollout status deployment/app --timeout=90s
echo 03-T2
start=$SECONDS
pids=()
for i in {2..11}; do
 (create "$i" "user-$i"; ready "$i"; echo "$i Ready in $((SECONDS-start))s") &
 pids+=("$!")
done
for pid in "${pids[@]}"; do wait "$pid"; done
echo "ten previews in $((SECONDS-start))s"
for i in {2..11}; do identity "$i"; done
echo 03-T3
dest=$(k -n pr-checks-3 get svc app -o jsonpath='{.spec.clusterIP}')
[[ $(k -n ingress-nginx exec probe -- curl -fsS --max-time 4 "http://$dest/identity") == 3 ]]
k -n pr-checks-2 exec deployment/app -- nslookup app.pr-checks-3.svc.cluster.local
k -n pr-checks-2 exec deployment/app -- wget -qO- http://127.0.0.1/identity
if k -n pr-checks-2 exec deployment/app -- wget -T 3 -O- "http://$dest/identity" >"$tmp/isolation" 2>&1; then
 echo "cross-preview connection succeeded"; exit 1
fi
cat "$tmp/isolation"
grep -Ei 'timed out|refused|unreachable' "$tmp/isolation"
echo 03-T4
start=$SECONDS
create 12 ttl 60s
id=$(uid 12)
ready 12
gone 12 "$id"
echo "TTL cleanup in $((SECONDS-start))s"
(( SECONDS-start <= 70 ))
echo 03-T5
for i in {13..17}; do create "$i" quota; ready "$i"; done
create 18 quota
k wait previewenvironment/case-18 --for=jsonpath='{.status.phase}'=Failed --timeout=30s
[[ $(k get previewenvironment case-18 -o jsonpath='{.status.conditions[0].reason}') == OwnerLimitExceeded ]]
absent=$(k get ns pr-checks-18 --ignore-not-found -o name)
[[ -z "$absent" ]]
echo 03-T6
create 19 restart
k wait --for=create ns/pr-checks-19 --timeout=30s
restart
ready 19
[[ $(k get ns -l "platform.ohanyere.cv/preview-uid=$(uid 19)" -o name) == namespace/pr-checks-19 ]]
[[ $(k -n pr-checks-19 get deployment -o name) == deployment.apps/app ]]
id=$(uid 19)
k delete previewenvironment case-19 --wait=false
gone 19 "$id"
echo "agent task and audit"
sed 's/enabled: true/enabled: false/' examples/task.yaml | k apply -f -
k wait previewenvironment/task-check --for=condition=Ready --timeout=90s
k get ns task-check
k create ns audit-fixture
k label ns audit-fixture platform.ohanyere.cv/preview=true
if audit >"$tmp/audit" 2>&1; then exit 1; fi
grep -Fx audit-fixture "$tmp/audit"
k delete ns audit-fixture
audit
echo 03-T7
: "${DB_SETUP:?provide the real db-provisioner installer and PostgreSQL fixture}"
check_db(){
 local count
 [[ $2 =~ ^[a-z0-9-]+$ ]]
 count=$(k -n "${PG_NAMESPACE:-database}" exec "${PG_POD:-postgres-0}" -- psql -U postgres -d postgres -XAt -v ON_ERROR_STOP=1 -c "SELECT count(*) FROM pg_database WHERE datname='$2'")
 echo "inventory $2 count=$count"
 if [[ $1 == present ]]; then [[ "$count" == 1 ]]; else [[ "$count" == 0 ]]; fi
}
"$DB_SETUP" "$cluster" "$KUBECONFIG"
k create ns retained
k apply -f - <<YAML
apiVersion: platform.ohanyere.cv/v1alpha1
kind: DatabaseRequest
metadata: {name: keep, namespace: retained}
spec:
  name: keep
  owner: {type: human, id: independent}
  team: independent
  size: small
  version: "16"
  deletionPolicy: retain
  backup: {schedule: "0 2 * * *", retentionDays: 7}
YAML
k -n retained wait databaserequest/keep --for=jsonpath='{.status.phase}'=Ready --timeout=120s
check_db present keep
for i in 20 21; do
 ttl=1h
 if [[ $i == 21 ]]; then ttl=120s; fi
 create "$i" dbteam "$ttl" adminer:standalone 8080 true
 id=$(uid "$i")
 ns="pr-checks-$i"
 ready "$i"
 db(){ k -n "$ns" get databaserequest preview -o "jsonpath={$1}"; }
 [[ $(db .metadata.ownerReferences[0].uid) == "$id" && $(db .spec.deletionPolicy) == delete ]]
 logical=$(db .spec.name)
 check_db present "$logical"
 k -n "$ns" exec deployment/app -- php -r '
 try {
   $conn=new PDO("pgsql:host=".getenv("DB_HOST").";port=".getenv("DB_PORT").";dbname=".getenv("DB_DATABASE"), getenv("DB_USERNAME"),getenv("DB_PASSWORD"));
   exit($conn->query("SELECT 1")->fetchColumn()==1?0:1);
 } catch(Throwable $e){exit(1);}'
 echo "SELECT 1 succeeded in $ns"
 secret=$(db .status.credentialsSecretRef.name)
 k -n preview-system logs deploy/manager >"$tmp/controller.log"
 k -n "$ns" get secret "$secret" -o json | python3 -c 'import sys,json,base64
password=base64.b64decode(json.load(sys.stdin)["data"]["password"])
if not password or password in open(sys.argv[1],"rb").read(): sys.exit("credential log check failed")' "$tmp/controller.log"
 if [[ $i == 20 ]]; then
   k -n "$ns" patch databaserequest preview --type=json -p='[{"op":"add","path":"/metadata/finalizers/-","value":"test.example.org/hold"}]'
   k delete previewenvironment case-20 --wait=false
   k -n "$ns" wait databaserequest/preview --for=jsonpath='{.metadata.deletionTimestamp}' --timeout=60s
   restart
   k get ns "$ns"
   workloads=$(k -n "$ns" get pod -l app=preview --ignore-not-found -o name)
   [[ -z "$workloads" ]]
   k -n "$ns" patch databaserequest preview --type=merge -p "$(k -n "$ns" get databaserequest preview -o json | python3 -c 'import json,sys; m=json.load(sys.stdin)["metadata"]; print(json.dumps({"metadata":{"resourceVersion":m["resourceVersion"],"finalizers":[f for f in m["finalizers"] if f!="test.example.org/hold"]}}))')"
 fi
 gone "$i" "$id"
 remaining=$(k -n "$ns" get databaserequests --ignore-not-found -o name)
 [[ -z "$remaining" ]]
 check_db absent "$logical"
 k -n retained get databaserequest keep
 check_db present keep
done
audit
