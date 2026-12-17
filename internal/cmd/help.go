package cmd

// Help text for each command. Examples cover a couple of clusters and a
// fleet of hundreds; flags shared by every fleet command are described once
// in rootLong.

const rootLong = `Run read-only kubectl operations across many clusters at once.

kubectl fleet queries every context in your kubeconfig in parallel and
merges the answers into one table, with a CONTEXT column. A cluster that
fails never stops the run: failures are summarised on stderr, grouped by
cause, and --strict turns them into a non-zero exit. When every context
fails the command exits non-zero regardless.

Choosing clusters (on every command):
  --contexts REGEX     contexts whose name matches; repeatable, any may match
                       (default: all)
  --exclude REGEX      leave out matching names, applied after --contexts
  --context NAME       exactly one context, overriding both
  --version V          server version matches V; repeatable, any may match
                       (1.29 = any 1.29.x, vendor suffixes ignored)
  --skip-unreachable   leave out clusters that cannot be reached, as a skip
                       rather than a failure (not on contexts)

Output and failures:
  -o table|wide|json|yaml|name|markdown|html, --no-headers
  --errors             show each failed context and its full error
  --strict             exit non-zero if any context failed
  --parallelism N      contexts queried at once (32; 16 for get)

kubectl's global flags (--kubeconfig, --as, --request-timeout, ...) apply
to every context. --cluster, --user, --server and --tls-server-name are
rejected, and --token needs --context, since across a fleet they would
point every context at one target or send one cluster's secret to all.`

const rootExample = `  # Which contexts can I reach?
  kubectl fleet contexts --check

  # Health of every production cluster, biggest first
  kubectl fleet status --contexts '^prod-' --sort-by nodes

  # Crashlooping or unready pods anywhere in the fleet
  kubectl fleet get pods -A --problems

  # Control planes, kubelets and add-ons still on 1.29
  kubectl fleet version --detailed --version 1.29`

const contextsLong = `List kubeconfig contexts, optionally probing each one's API server.

Without --check this only reads your kubeconfig. --check calls /version on
every context (each with its own --timeout) and adds REACHABLE, VERSION,
LATENCY and ERROR columns. Unlike the other commands, contexts keeps a row
for every context it could not reach, since reachability is its subject.

--unreachable probes like --check and lists only the contexts that are
down, along with why.`

const contextsExample = `  # Every context in the kubeconfig
  kubectl fleet contexts

  # Probe reachability, 2 seconds per context
  kubectl fleet contexts --check --timeout 2s

  # Just the ones that are down, with the cause
  kubectl fleet contexts --unreachable

  # CI gate: fail if any production context is unreachable
  kubectl fleet contexts --contexts '^prod-' --check --strict`

const getLong = `Get a resource across every selected context, like kubectl get.

Columns come from each API server, exactly as kubectl shows them,
including a custom resource's own printer columns. Clusters on different
versions can render different columns; they are merged by name and a
cluster leaves blank what it lacks. --server-print=false uses the plugin's
built-in columns, which are also the fallback for an API that cannot
render tables.

Without -n or -A each context is queried in its own namespace (default
"default"). get KIND NAME skips contexts that don't have the object and
fails only when none do; with -A it finds the name in every namespace.

--problems keeps only unhealthy rows, judged from the STATUS and READY
columns of any kind: a STATUS other than Running, Completed, Ready, Bound
and similar, or READY short of its target (1/2). Finished Job pods and
cordoned nodes count as healthy.

-o json|yaml prints a v1 List of full objects, each annotated with
kubectl-fleet/context; it streams as clusters answer.`

const getExample = `  # Pods in each context's own namespace
  kubectl fleet get pods

  # Deployments in one namespace on production clusters
  kubectl fleet get deploy -n payments --contexts '^prod-'

  # Only unhealthy pods, fleet-wide
  kubectl fleet get pods -A --problems

  # Where does the api deployment run, in any namespace?
  kubectl fleet get deploy api -A

  # Argo CD applications with their sync and health columns
  kubectl fleet get applications -A

  # Scripting: one context/namespace/name per line
  kubectl fleet get pods -A -l app=api -o name`

const statusLong = `Summarise each cluster's health: control-plane version, nodes
ready/total, and pod counts (running, pending, crashlooping), with failed
pods, total pods and the namespaces with the most Pending or Failed pods
under -o wide.

Running pods are read as compact server-side table rows, which carry no
namespace, so crashlooping pods are counted but not placed in a namespace.
--since reads Running pods in full, as it needs each container's last exit.

--problems keeps clusters with NotReady nodes or Pending, Failed or
crashlooping pods. --sort-by nodes|pods|version puts the largest (or
newest) first, --sort-by context orders by name, and --top N keeps the
first N after sorting. --since adds a count of containers restarted in
that window.

-o json|yaml prints one record per context with numeric fields; a failed
context has only context and error.`

const statusExample = `  # Every cluster
  kubectl fleet status

  # Only clusters with something wrong
  kubectl fleet status --problems

  # The 10 largest clusters by pod count
  kubectl fleet status --sort-by pods --top 10

  # Restarts in the last hour, production only
  kubectl fleet status --contexts '^prod-' --since 1h

  # Crashlooping clusters from JSON
  kubectl fleet status -o json | jq -r '.[] | select(.podsCrashLoop > 0) | .context'`

const versionLong = `Print the plugin's version and each cluster's control-plane version.

--detailed adds what runs on the nodes and in kube-system: kubelet, OS
image, kernel, container runtime and architecture (with node counts), and
the image tag of every kube-system Deployment and DaemonSet (CoreDNS,
kube-proxy, the CNI, CSI drivers...). By default it prints the fleet-wide
spread: each component's versions and how many clusters run each.
--per-cluster (or -o wide) gives one row per context, and -o json the full
per-cluster detail.

A cluster where you may not list nodes or kube-system workloads returns a
partial result, noted on stderr, rather than failing.`

const versionExample = `  # Control-plane version of every cluster
  kubectl fleet version

  # Version spread across the fleet: control planes, kubelets, add-ons
  kubectl fleet version --detailed

  # Kubelet skew and add-on versions per cluster, before an upgrade
  kubectl fleet version --detailed --per-cluster --version 1.29

  # Only the plugin's own version
  kubectl fleet version --client`

const reportLong = `Write one shareable report on the selected clusters: a verdict, the
items that need attention, a fleet overview and a row per cluster.

The report collects, per cluster, the control-plane and kubelet versions,
nodes ready/total, zones, instance types, how nodes are provisioned
(Karpenter NodePool, EKS node group or other), pods running, pending and
crashlooping, and the kube-system component versions. Pods are read as
four lists by phase: Running pods as compact table rows, Pending and
Failed pods in full. Crashlooping pods are counted, not placed in a
namespace.

Needs attention lists, most severe first: contexts that failed (including
those --skip-unreachable skipped), clusters whose nodes or pods could not be
listed, NotReady nodes, crashlooping pods, pods Pending longer than
--pending-for and, with --expect-version, control planes or kubelets on
another version. Pods in phase Failed and partial kube-system data are
listed as information only: they never change the exit code.

Formats: text (default; paste into a chat message as a code block),
markdown, html (one self-contained page), json and yaml (for scripts).
Failures appear as a short cause such as "timed out"; server addresses and
raw errors never reach the report. Context, namespace, node pool and node
group names, zones and instance types do.

Exit codes: 0 all clear, 2 the report lists something that needs attention,
1 no report was written (bad flags, unreadable kubeconfig, no contexts).`

const reportExample = `  # Are the production clusters healthy?
  kubectl fleet report --contexts '^prod-eu' --contexts '^prod-us'

  # Is every cluster on 1.30? Share it as a web page
  kubectl fleet report --expect-version 1.30 -o html > fleet.html

  # Markdown for a ticket or a wiki page
  kubectl fleet report --contexts '^prod-' -o markdown > fleet.md

  # In a script: alert only when something needs attention
  kubectl fleet report -o json > fleet.json; [ $? -eq 2 ] && notify fleet.json`

const mcpLong = `Serve the fleet to AI agents over the Model Context Protocol (MCP).

The server exposes six read-only tools, each a fan-out across the selected
contexts like the matching command: fleet_contexts, fleet_status,
fleet_problems, fleet_versions, fleet_report and fleet_get. A cluster that
fails is listed in the result's errors; the other clusters still answer.

Read-only is enforced below the tools: every request to a fleet cluster
passes a transport guard that refuses anything but GET, and the exec,
attach, portforward and proxy subresources, before it leaves the process.
fleet_get serves an allowlist of kinds, never Secrets, and redacts
ConfigMap data and container env values.

Transports:
  stdio (default)   for an agent that starts the server itself, such as
                    Claude Code or Claude Desktop
  --http ADDR       streamable HTTP at /mcp, for agents in a cluster.
                    Bearer tokens are checked with a Kubernetes TokenReview
                    and must carry the audience kubectl-fleet-mcp
                    (--audience). --auth=none is refused unless ADDR is a
                    loopback address. /healthz serves both probes; /readyz is
                    503 while no fleet context accepts its credential, for
                    alerting.

Results are capped at --max-bytes of JSON, except errors and warnings; a
longer result comes back with truncated set and a nextCursor to fetch the
rest. See docs/mcp.md.`

const mcpExample = `  # stdio, as an agent starts it (Claude Code: claude mcp add fleet -- kubectl fleet mcp)
  kubectl fleet mcp

  # Only production clusters, and a smaller result cap
  kubectl fleet mcp --contexts '^prod-' --max-bytes 16384

  # In a cluster: HTTP, tokens reviewed by the in-cluster API server
  kubectl fleet mcp --http :8080 --allow-user system:serviceaccount:agents:sre-agent

  # Local HTTP without auth, for trying a client
  kubectl fleet mcp --http 127.0.0.1:8080 --auth none`
