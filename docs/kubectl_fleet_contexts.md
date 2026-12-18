## kubectl fleet contexts

List kubeconfig contexts, with optional reachability probe

### Synopsis

List kubeconfig contexts, optionally probing each one's API server.

Without --check this only reads your kubeconfig. --check calls /version on
every context (each with its own --timeout) and adds REACHABLE, VERSION,
LATENCY and ERROR columns. Unlike the other commands, contexts keeps a row
for every context it could not reach, since reachability is its subject.

--unreachable probes like --check and lists only the contexts that are
down, along with why.

```
kubectl fleet contexts [flags]
```

### Examples

```
  # Every context in the kubeconfig
  kubectl fleet contexts

  # Probe reachability, 2 seconds per context
  kubectl fleet contexts --check --timeout 2s

  # Just the ones that are down, with the cause
  kubectl fleet contexts --unreachable

  # CI gate: fail if any production context is unreachable
  kubectl fleet contexts --contexts '^prod-' --check --strict
```

### Options

```
      --check                  probe each context's /version endpoint
      --contexts stringArray   regex selecting kubeconfig contexts by name; repeatable, any may match (default: all)
      --exclude string         regex of context names to leave out, applied after --contexts
  -h, --help                   help for contexts
      --no-headers             suppress header row in table/wide output
  -o, --output string          output format: table|wide|json|yaml|name|markdown|html (default "table")
      --parallelism int        max contexts probed at once (0=unbounded) (default 32)
      --strict                 exit non-zero if any probed context is unreachable (requires --check)
      --timeout duration       per-context probe timeout (default 5s)
      --unreachable            list only contexts whose API server cannot be reached, with the cause; implies --check
      --version stringArray    keep contexts whose server version matches; repeatable, any may match (1.29 = any 1.29.x)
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

