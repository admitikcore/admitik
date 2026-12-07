#!/usr/bin/env bash
#
# PoC of the trigger refactor against a throwaway kind cluster.
#
# It covers what the filters have to survive: several resource types and several entries of the
# same resource type in one policy, the same entry repeated, filters that narrow the watch and
# filters that cannot, a cluster scoped type with a namespace filter, and three kinds of policy
# reading the same trigger definition.
#
# The cluster has to exist already and have the controller installed:
#   kind create cluster --name admitik-trigger
#   kind load docker-image admitik:trigger-poc --name admitik-trigger
#   kubectl apply -f dist/install.yaml

set -uo pipefail
cd "$(dirname "$0")/.."

CONTEXT=${CONTEXT:-kind-admitik-trigger}
KUBECTL="kubectl --context ${CONTEXT}"

failed=0
pass() { printf '  \033[32mPASS\033[0m %s\n' "$*"; }
fail() { printf '  \033[31mFAIL\033[0m %s\n' "$*"; failed=$((failed + 1)); }
section() { printf '\n\033[1m%s\033[0m\n' "$*"; }

# create <description> <namespace> <expectation> [manifest]. Without a manifest it reads stdin
create() {
	local description=$1 namespace=$2 expectation=$3 manifest=${4:-}
	local output status

	if [ -z "${manifest}" ]; then
		manifest=$(cat)
	fi

	output=$(printf '%s' "${manifest}" | ${KUBECTL} -n "${namespace}" apply -f - 2>&1)
	status=$?

	case "${expectation}:${status}" in
	allow:0)
		pass "${description}"
		;;
	deny:0)
		fail "${description}: the object was accepted"
		;;
	deny:*)
		if echo "${output}" | grep -qi "admitik"; then
			pass "${description}"
		else
			fail "${description}: rejected by something else: $(echo "${output}" | head -1)"
		fi
		;;
	allow:*)
		fail "${description}: $(echo "${output}" | head -2 | tr '\n' ' ')"
		;;
	esac
}

pod() {
	cat <<-YAML
		apiVersion: v1
		kind: Pod
		metadata:
		  name: $1
		  labels: {$2}
		spec:
		  containers:
		    - name: one
		      image: nginx
	YAML
}

configmap() {
	cat <<-YAML
		apiVersion: v1
		kind: ConfigMap
		metadata:
		  name: $1
		  labels: {$2}
		data:
		  key: value
	YAML
}

section "Cleaning a previous run"
for policy in v1-exact-ns v2-regex-ns v3-labels v4-same-gvr-twice v5-repeated-entry \
	v6-cluster-scoped v7-wide v8-sources-cel v9-placeholder v10-delete; do
	${KUBECTL} delete clustervalidationpolicy "${policy}" --ignore-not-found >/dev/null 2>&1
done
${KUBECTL} delete clustermutationpolicy m1-mutates-a --ignore-not-found >/dev/null 2>&1
${KUBECTL} delete clustergenerationpolicy g1-baseline --ignore-not-found >/dev/null 2>&1
${KUBECTL} delete clustergenerationpolicy g2-watched --ignore-not-found >/dev/null 2>&1
for namespace in poc-a poc-b poc-c team-core other cel-a cel-b; do
	${KUBECTL} delete namespace "${namespace}" --ignore-not-found --wait=true >/dev/null 2>&1
done

# Objects a previous run generated outlive the policies: keep recycling marks nothing, so the
# prune does not remove them
for namespace in $(${KUBECTL} get namespaces -o jsonpath='{.items[*].metadata.name}'); do
	${KUBECTL} -n "${namespace}" delete configmap baseline --ignore-not-found >/dev/null 2>&1
done

section "Restarting the controller, so this run owns the log"
${KUBECTL} -n admitik rollout restart deploy/admitik-controller-manager >/dev/null
${KUBECTL} -n admitik rollout status deploy/admitik-controller-manager --timeout=120s >/dev/null
RUN_STARTED_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
LOGS="${KUBECTL} -n admitik logs deploy/admitik-controller-manager --since-time=${RUN_STARTED_AT}"

section "Creating the namespaces"
for namespace in poc-a poc-b poc-c team-core other cel-a cel-b; do
	${KUBECTL} create namespace "${namespace}" >/dev/null
done
${KUBECTL} label namespace poc-a team=core >/dev/null
${KUBECTL} label namespace poc-b team=payments >/dev/null
${KUBECTL} label namespace poc-c team=core >/dev/null
${KUBECTL} label namespace team-core team=core >/dev/null
${KUBECTL} label namespace other team=other >/dev/null

# The objects have to exist before the watches start, so the cache size of each scope means something
section "Seeding the objects the watches share"
for index in $(seq 1 30); do
	${KUBECTL} -n poc-b apply -f - >/dev/null <<-YAML
		apiVersion: v1
		kind: ConfigMap
		metadata:
		  name: bulk-${index}
		  labels: {block: none, watch: "no"}
		data: {key: value}
	YAML
done
for index in $(seq 1 3); do
	${KUBECTL} -n poc-c apply -f - >/dev/null <<-YAML
		apiVersion: v1
		kind: ConfigMap
		metadata:
		  name: watched-${index}
		  labels: {block: none, watch: "yes"}
		data: {key: value}
	YAML
done

section "Applying the policies"
${KUBECTL} apply -f - >/dev/null <<-'YAML'
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v1-exact-ns
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [poc-a]
	  conditions:
	    - name: not-the-flagged
	      engine: cel
	      key: 'object.metadata.labels.block != "exact"'
	      value: "true"
	  message:
	    engine: plain
	    template: blocked by v1
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v2-regex-ns
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchRegex:
	              expression: "^poc-"
	  conditions:
	    - name: not-the-flagged
	      engine: cel
	      key: 'object.metadata.labels.block != "regex"'
	      value: "true"
	  message:
	    engine: plain
	    template: blocked by v2
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v3-labels
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [poc-b]
	          metadata:
	            matchLabels:
	              tier: backend
	  conditions:
	    - name: not-the-flagged
	      engine: cel
	      key: 'object.metadata.labels.block != "labels"'
	      value: "true"
	  message:
	    engine: plain
	    template: blocked by v3
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v4-same-gvr-twice
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: configmaps
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [poc-a]
	      - group: ""
	        version: v1
	        resource: configmaps
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [poc-b]
	  conditions:
	    - name: not-the-flagged
	      engine: cel
	      key: 'object.metadata.labels.block != "twice"'
	      value: "true"
	  message:
	    engine: plain
	    template: blocked by v4
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v5-repeated-entry
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [poc-c]
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [poc-c]
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [poc-c]
	  conditions:
	    - name: not-the-flagged
	      engine: cel
	      key: 'object.metadata.labels.block != "repeated"'
	      value: "true"
	  message:
	    engine: plain
	    template: blocked by v5
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v6-cluster-scoped
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: namespaces
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [poc-a]
	  conditions:
	    - name: not-that-one
	      engine: cel
	      key: 'object.metadata.name != "cluster-scoped-poc"'
	      value: "true"
	  message:
	    engine: plain
	    template: blocked by v6
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v7-wide
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: configmaps
	        operations: [CREATE]
	        filters:
	          name:
	            matchRegex:
	              expression: "^never-"
	  message:
	    engine: plain
	    template: blocked by v7
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterGenerationPolicy
	metadata:
	  name: g2-watched
	spec:
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: configmaps
	        filters:
	          metadata:
	            matchLabels:
	              watch: "yes"
	      - group: ""
	        version: v1
	        resource: configmaps
	        filters:
	          name:
	            matchRegex:
	              expression: "^never-"
	  objects:
	    - definition:
	        engine: plain+cel
	        template: |
	          apiVersion: v1
	          kind: ConfigMap
	          metadata:
	            name: "copy-{{cel: object.metadata.name}}"
	            namespace: "{{cel: object.metadata.namespace}}"
	            labels:
	              block: none
	              watch: "no"
	          data:
	            copied: "yes"
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v10-delete
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: configmaps
	        operations: [DELETE]
	  conditions:
	    - name: any-name-passes
	      engine: cel
	      key: 'object.metadata.name != ""'
	      value: "true"
	  message:
	    engine: plain
	    template: blocked by v10
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterMutationPolicy
	metadata:
	  name: m1-mutates-a
	spec:
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [poc-a]
	  patch:
	    type: jsonmerge
	    engine: plain
	    template: |
	      metadata:
	        labels:
	          mutated: "yes"
	---
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterGenerationPolicy
	metadata:
	  name: g1-baseline
	spec:
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: namespaces
	        filters:
	          metadata:
	            matchLabels:
	              team: core
	      - group: ""
	        version: v1
	        resource: namespaces
	        filters:
	          name:
	            matchRegex:
	              expression: "^poc-"
	  objects:
	    - definition:
	        engine: plain+cel
	        template: |
	          apiVersion: v1
	          kind: ConfigMap
	          metadata:
	            name: baseline
	            namespace: "{{cel: object.metadata.name}}"
	            labels:
	              block: none
	          data:
	            owner: admitik
	        # the label keeps the other policies able to evaluate it
	YAML

# The webhook configurations and the watches are written by the leader, which takes over a lease
# from the replica that was running before the restart
section "Waiting for the leader"
for attempt in $(seq 1 90); do
	rules=$(${KUBECTL} get validatingwebhookconfiguration admitik-cluster-validation-policy \
		-o jsonpath='{.webhooks[0].rules}' 2>/dev/null)
	if printf '%s' "${rules}" | grep -q "pods" &&
		${LOGS} | grep -q '"Informer cache is filled".*Resource=namespaces'; then
		printf '  %s\n' "the leader is serving (${attempt}s)"
		break
	fi
	sleep 1
done

section "A namespace filter with one value"
create "pods in poc-a are intercepted" poc-a deny "$(pod v1 "block: exact")"
create "the same pod in poc-b is left alone" poc-b allow "$(pod v1 "block: exact")"

section "A namespace filter with a regex"
create "a pod matching the regex namespace reaches the policy" poc-b deny "$(pod v2 "block: regex")"
create "a namespace out of the regex is left alone" other allow "$(pod v2 "block: regex")"

section "A label filter"
create "a pod with the label reaches the policy" poc-b deny "$(pod v3 "block: labels, tier: backend")"
create "a pod without the label does not" poc-b allow "$(pod v3 "block: labels, tier: frontend")"
create "the same labels in another namespace do not" poc-c allow "$(pod v3 "block: labels, tier: backend")"

section "The same resource type twice in one policy"
create "the first entry covers its namespace" poc-a deny "$(configmap v4 "block: twice")"
create "the second entry covers its namespace" poc-b deny "$(configmap v4 "block: twice")"
create "a namespace out of both entries is left alone" poc-c allow "$(configmap v4 "block: twice")"

section "The same entry repeated three times"
create "the repeated entry still matches" poc-c deny "$(pod v5 "block: repeated")"

section "A deletion carries the object as its previous state"
${KUBECTL} -n poc-a apply -f - >/dev/null <<-YAML
	apiVersion: v1
	kind: ConfigMap
	metadata:
	  name: doomed
	  labels: {block: none}
	data: {key: value}
	YAML

output=$(${KUBECTL} -n poc-a delete configmap doomed 2>&1)
if [ $? -eq 0 ] && ! ${KUBECTL} -n poc-a get configmap doomed >/dev/null 2>&1; then
	pass "the conditions read the object of a deletion"
else
	fail "the deletion was rejected: ${output}"
fi

section "A cluster scoped type with a namespace filter"
create "a cluster scoped object never matches a namespace filter" default allow <<-YAML
	apiVersion: v1
	kind: Namespace
	metadata:
	  name: cluster-scoped-poc
	YAML
${KUBECTL} delete namespace cluster-scoped-poc --wait=false >/dev/null 2>&1

section "Mutation reads the same trigger"
${KUBECTL} apply -n poc-a -f - >/dev/null <<-YAML
	apiVersion: v1
	kind: Pod
	metadata:
	  name: mutated
	  labels: {block: none}
	spec:
	  containers:
	    - name: one
	      image: nginx
	YAML
${KUBECTL} apply -n poc-b -f - >/dev/null <<-YAML
	apiVersion: v1
	kind: Pod
	metadata:
	  name: untouched
	  labels: {block: none}
	spec:
	  containers:
	    - name: one
	      image: nginx
	YAML

if [ "$(${KUBECTL} -n poc-a get pod mutated -o jsonpath='{.metadata.labels.mutated}')" = "yes" ]; then
	pass "the pod of the narrowed namespace was mutated"
else
	fail "the pod of the narrowed namespace was not mutated"
fi

if [ -z "$(${KUBECTL} -n poc-b get pod untouched -o jsonpath='{.metadata.labels.mutated}')" ]; then
	pass "the pod outside the filters was left alone"
else
	fail "the pod outside the filters was mutated"
fi

section "Generation with two triggers of the same resource type"
for attempt in $(seq 1 30); do
	${KUBECTL} -n poc-a get configmap baseline >/dev/null 2>&1 &&
		${KUBECTL} -n team-core get configmap baseline >/dev/null 2>&1 && break
	sleep 1
done
for namespace in poc-a poc-b team-core; do
	if ${KUBECTL} -n "${namespace}" get configmap baseline >/dev/null 2>&1; then
		pass "the baseline exists in ${namespace}"
	else
		fail "the baseline is missing in ${namespace}"
	fi
done
if ${KUBECTL} -n other get configmap baseline >/dev/null 2>&1; then
	fail "the baseline exists in a namespace no trigger covers"
else
	pass "the baseline does not exist where no trigger covers"
fi


for attempt in $(seq 1 30); do
	${KUBECTL} -n poc-c get configmap copy-watched-1 >/dev/null 2>&1 && break
	sleep 1
done

if ${KUBECTL} -n poc-c get configmap copy-watched-1 >/dev/null 2>&1; then
	pass "the object with the label woke the policy up"
else
	fail "the object with the label did not wake the policy up"
fi

if ${KUBECTL} -n poc-b get configmap copy-bulk-1 >/dev/null 2>&1; then
	fail "an object without the label woke the policy up"
else
	pass "an object without the label was left alone"
fi

section "Every event is handled once"
sleep 3
duplicated=$(${LOGS} | grep -c '"msg":"policy decision".*"policy":"v5-repeated-entry"' || true)
if [ "${duplicated}" -le 1 ]; then
	pass "one object, one decision line (${duplicated})"
else
	fail "one object produced ${duplicated} decision lines"
fi

section "The watches"
watches=$(${LOGS} |
	grep '"Informer cache is filled"' |
	sed -e 's/.*"gvr":"[^"]*Resource=\([^"]*\)".*"namespace":"\([^"]*\)".*"labelSelector":"\([^"]*\)".*"objects":\([0-9]*\).*/\1|\2|\3|\4/' |
	sort -t'|' -k1,1 -k2,2)
printf '%s\n' "${watches}" | while IFS='|' read -r resource namespace selector objects; do
	printf '  %-14s ns=%-8s selector=%-14s objects=%s\n' "${resource}" "${namespace:--}" "${selector:--}" "${objects}"
done

wide=$(printf '%s\n' "${watches}" | awk -F'|' '$1=="configmaps" && $3=="" {print $4}')
narrow=$(printf '%s\n' "${watches}" | awk -F'|' '$1=="configmaps" && $3!="" {print $4}')

if [ -n "${wide}" ] && [ -n "${narrow}" ] && [ "${narrow}" -lt "${wide}" ]; then
	pass "the narrowed watch holds ${narrow} objects, the whole resource type holds ${wide} ($((100 - narrow * 100 / wide))% less)"
else
	fail "the narrowed watch (${narrow:-none}) is not smaller than the whole type (${wide:-none})"
fi

section "Sources keep their inline expressions"
${KUBECTL} apply -f - >/dev/null <<-'YAML'
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v8-sources-cel
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: [cel-a, cel-b]
	  sources:
	    - group: ""
	      version: v1
	      resource: configmaps
	      filters:
	        namespace:
	          matchList: ["{{cel: object.metadata.namespace }}"]
	        metadata:
	          matchLabels:
	            block: none
	  conditions:
	    - name: the-source-of-my-namespace-exists
	      engine: cel
	      key: sources[0].size() > 0
	      value: "true"
	  message:
	    engine: plain
	    template: blocked by v8
	YAML

${KUBECTL} -n cel-a apply -f - >/dev/null <<-YAML
	apiVersion: v1
	kind: ConfigMap
	metadata:
	  name: settings
	  labels: {block: none}
	data: {key: value}
	YAML

sleep 5

create "the source is the one of the namespace that woke the policy" cel-a allow \
	"$(pod v8 "block: none")"
create "a namespace without that source rejects the object" cel-b deny "$(pod v8 "block: none")"

section "A trigger filter cannot carry an inline expression"
${KUBECTL} apply -f - >/dev/null <<-'YAML'
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: v9-placeholder
	spec:
	  failureAction: enforce
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	        filters:
	          namespace:
	            matchList: ["{{cel: object.metadata.namespace }}"]
	  message:
	    engine: plain
	    template: blocked by v9
	YAML
sleep 5
create "the policy is skipped, not matched as a literal" cel-a allow "$(pod v9 "block: none")"

if ${LOGS} | grep -q "a trigger filter cannot use"; then
	pass "the log says why the trigger was skipped"
else
	fail "the log does not explain the placeholder in the trigger"
fi

section "What the API server rejects"
# reject <description> [manifest]. Without a manifest it reads stdin
reject() {
	local description=$1 manifest=${2:-}

	if [ -z "${manifest}" ]; then
		manifest=$(cat)
	fi

	if printf '%s' "${manifest}" | ${KUBECTL} apply --dry-run=server -f - >/dev/null 2>&1; then
		fail "${description}: the object was accepted"
	else
		pass "${description}"
	fi
}

reject "a validation policy without operations" <<-YAML
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: no-operations
	spec:
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	  message:
	    engine: plain
	    template: no
	YAML

reject "a validation policy with a schedule" <<-YAML
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterValidationPolicy
	metadata:
	  name: scheduled
	spec:
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [CREATE]
	    schedules: ["0 3 * * *"]
	  message:
	    engine: plain
	    template: no
	YAML

reject "a policy without triggers" <<-YAML
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterGenerationPolicy
	metadata:
	  name: no-triggers
	spec:
	  triggers:
	    resources: []
	  objects:
	    - definition:
	        engine: plain
	        template: |
	          apiVersion: v1
	          kind: ConfigMap
	          metadata:
	            name: one
	YAML

reject "a generation policy that wakes up on DELETE" <<-YAML
	apiVersion: admitik.dev/v1alpha1
	kind: ClusterGenerationPolicy
	metadata:
	  name: wakes-on-delete
	spec:
	  triggers:
	    resources:
	      - group: ""
	        version: v1
	        resource: pods
	        operations: [DELETE]
	  objects:
	    - definition:
	        engine: plain
	        template: |
	          apiVersion: v1
	          kind: ConfigMap
	          metadata:
	            name: one
	YAML

section "Errors in the log"
# The placeholder policy is expected to log one error, that is what the check above looks for
errors=$(${LOGS} | grep '"level":"error"' | grep -vc "a trigger filter cannot use")
if [ "${errors}" -eq 0 ]; then
	pass "the controller logged no errors"
else
	fail "the controller logged ${errors} errors"
	${LOGS} | grep '"level":"error"' | head -5
fi

echo
if [ "${failed}" -gt 0 ]; then
	printf '\033[31m%d checks failed\033[0m\n' "${failed}"
	exit 1
fi
printf '\033[32mEvery check passed\033[0m\n'
