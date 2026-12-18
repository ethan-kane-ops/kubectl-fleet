## kubectl fleet mcp

Serve read-only fleet tools to AI agents over the Model Context Protocol

### Synopsis

Serve the fleet to AI agents over the Model Context Protocol (MCP).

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
rest. See docs/mcp.md.

```
kubectl fleet mcp [flags]
```

### Examples

```
  # stdio, as an agent starts it (Claude Code: claude mcp add fleet -- kubectl fleet mcp)
  kubectl fleet mcp

  # Only production clusters, and a smaller result cap
  kubectl fleet mcp --contexts '^prod-' --max-bytes 16384

  # In a cluster: HTTP, tokens reviewed by the in-cluster API server
  kubectl fleet mcp --http :8080 --allow-user system:serviceaccount:agents:sre-agent

  # Local HTTP without auth, for trying a client
  kubectl fleet mcp --http 127.0.0.1:8080 --auth none
```

### Options

```
      --allow-kind stringArray     also serve this kind through fleet_get, as resource.group (applications.argoproj.io); repeatable. Secrets are always refused
      --allow-user stringArray     only this authenticated user may call the server (system:serviceaccount:NS:NAME); repeatable (default: any user the token review accepts)
      --audience stringArray       audience a bearer token must carry; repeatable, any may match; set to "" to accept the API server's own audience (default [kubectl-fleet-mcp])
      --auth string                HTTP auth: tokenreview (bearer token checked by a Kubernetes TokenReview) or none (loopback addresses only) (default "tokenreview")
      --auth-context string        kubeconfig context whose API server reviews tokens (default: the in-cluster service account)
      --cluster-timeout duration   longest one cluster may take within a tool call; a slower cluster is reported as failed (default 20s)
      --contexts stringArray       regex of the contexts the server exposes; repeatable, any may match (default: all)
      --exclude string             regex of context names the server never exposes
  -h, --help                       help for mcp
      --http string                serve streamable HTTP on this address (:8080, 127.0.0.1:8080) instead of stdio
      --max-bytes int              cap on one tool result's JSON, except errors and warnings; longer results are paged with a cursor (default 32768)
      --parallelism int            max contexts queried at once by one tool call (0=unbounded) (default 16)
```

### Options inherited from parent commands

```
      --as string                      Username to impersonate for the operation. User could be a regular user or a service account in a namespace.
      --as-group stringArray           Group to impersonate for the operation, this flag can be repeated to specify multiple groups.
      --as-uid string                  UID to impersonate for the operation.
      --as-user-extra stringArray      User extras to impersonate for the operation, this flag can be repeated to specify multiple values for the same key.
      --cache-dir string               Default cache directory (default "$HOME/.kube/cache")
      --certificate-authority string   Path to a cert file for the certificate authority
      --client-certificate string      Path to a client certificate file for TLS
      --client-key string              Path to a client key file for TLS
      --cluster string                 The name of the kubeconfig cluster to use
      --context string                 The name of the kubeconfig context to use
      --disable-compression            If true, opt-out of response compression for all requests to the server
      --insecure-skip-tls-verify       If true, the server's certificate will not be checked for validity. This will make your HTTPS connections insecure
      --kubeconfig string              Path to the kubeconfig file to use for CLI requests.
  -n, --namespace string               If present, the namespace scope for this CLI request
      --proxy-url string               Proxy URL to use for requests to the API server
      --request-timeout string         The length of time to wait before giving up on a single server request. Non-zero values should contain a corresponding time unit (e.g. 1s, 2m, 3h). A value of zero means don't timeout requests. (default "0")
  -s, --server string                  The address and port of the Kubernetes API server
      --tls-server-name string         Server name to use for server certificate validation. If it is not provided, the hostname used to contact the server is used
      --token string                   Bearer token for authentication to the API server
      --user string                    The name of the kubeconfig user to use
```

### SEE ALSO

* [kubectl fleet](kubectl_fleet.md)	 - Multi-cluster operational awareness for K8s fleets

