# seaweedfs-operator

![Version: 0.2.0](https://img.shields.io/badge/Version-0.2.0-informational?style=flat-square) ![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square) ![AppVersion: 1.0.46](https://img.shields.io/badge/AppVersion-1.0.46-informational?style=flat-square)

A Helm chart for the seaweedfs-operator

## Maintainers

| Name | Email | Url |
| ---- | ------ | --- |
| chrislusf |  | <https://github.com/chrislusf> |

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| affinity | object | `{}` |  |
| bucketUsage | object | `{"refreshInterval":""}` | Bucket usage stats refresh configuration. The operator periodically calls collection.list per Seaweed cluster and patches status.usage on each Bucket. Leave refreshInterval empty to use the in-binary default (5m). Set to "0s" to disable the loop entirely. |
| commonAnnotations | object | `{}` | Annotations for all the deployed objects |
| commonLabels | object | `{}` | Labels for all the deployed objects |
| crds.create | bool | `true` | Install the Seaweed CRD as part of the release. Set to false when the CRD is managed out-of-band (e.g., cluster-scoped GitOps or a shared CRD across namespaces) so `helm install/upgrade` won't try to create or adopt it. |
| csiDriver.enabled | bool | `false` | Register the SeaweedCSIDriver controller by setting ENABLE_CSI_DRIVER=true on the manager, and grant the manager the extra RBAC that controller needs (CSIDrivers, StorageClasses, nodes, PersistentVolumes, and cluster-wide bind/escalate on roles so it can create the driver's own ClusterRoles). Off by default, matching the manager's own default; a default install gets none of those grants. |
| extraEnv | list | `[]` | Additional environment variables for the manager container. Takes the usual env list form, so a value can come from a secretKeyRef or fieldRef as well as a literal. ENABLE_CSI_DRIVER is rejected here — set csiDriver.enabled, which also grants the matching RBAC. |
| extraVolumeMounts | list | `[]` | Additional volume mounts on the manager container, matching extraVolumes. |
| extraVolumes | list | `[]` | Additional volumes on the manager pod holding the PEM files (CA bundle, client certificate and key) the operator dials Seaweed clusters with when a Seaweed CR uses spec.tls.source.volume. Pair with extraVolumeMounts and a SEAWEED_TLS_DIR entry in extraEnv. A workload-identity CSI driver that only mounts an API socket (e.g. csi.spiffe.io) needs an agent such as spiffe-helper to write the PEM files first. |
| fullnameOverride | string | `""` | String to fully override common.names.fullname template |
| global | object | `{"imageRegistry":""}` | Global Docker image parameters. global.imageRegistry, when set, overrides the registry of every image in the chart; leave empty to use each image's own. |
| grafanaDashboard.additionalLabels | object | `{"grafana_dashboard":"1"}` | Labels added to the Grafana Dashboard ConfigMap so the Grafana sidecar discovers it. kube-prometheus-stack only matches `grafana_dashboard: "1"`; the standalone grafana chart matches any value. Set a key to `null` to drop it — an empty map merges with the default rather than replacing it. |
| grafanaDashboard.enabled | bool | `true` | Enable or disable Grafana Dashboard configmap |
| healthProbe.port | int | `8081` | Port used by the manager's liveness and readiness endpoints. Must be a valid TCP port and differ from port.number and, when webhooks are enabled, from webhook port 9443. |
| image.pullPolicy | string | `"IfNotPresent"` | Specify a imagePullPolicy # Defaults to 'Always' if image tag is 'latest', else set to 'IfNotPresent' # ref: http://kubernetes.io/docs/user-guide/images/#pre-pulling-images |
| image.registry | string | `"chrislusf"` |  |
| image.repository | string | `"seaweedfs-operator"` |  |
| image.tag | string | `""` | tag of image to use. Defaults to appVersion in Chart.yaml |
| nameOverride | string | `""` | String to partially override common.names.fullname template (will maintain the release name) |
| nodeSelector | object | `{}` |  |
| podSecurityContext.fsGroup | int | `65532` |  |
| podSecurityContext.runAsNonRoot | bool | `true` |  |
| podSecurityContext.runAsUser | int | `65532` |  |
| podSecurityContext.seccompProfile.type | string | `"RuntimeDefault"` |  |
| port.name | string | `"http"` | name of the container port to use for the Kubernete service and ingress. "health" is reserved for the manager health port, and when webhooks are enabled "https" is reserved for the webhook port. |
| port.number | int | `8080` | container port number to use for the Kubernete service and ingress. When webhooks are enabled this must differ from webhook port 9443. |
| rbac.clusterWide | bool | `false` | Render one ClusterRole covering every namespace instead of the default namespaced Role. This is the pre-0.2.0 behaviour, and it grants the manager read and write on every Secret in the cluster: set it only when the operator must reconcile CRs across namespaces (or all of them). Cannot be combined with `watchNamespaces`. |
| rbac.create | bool | `true` | Create the Roles, ClusterRoles and bindings the chart would otherwise install. Set to false when RBAC is provisioned out-of-band (e.g., a restricted cluster where a platform team owns it). Two service accounts then need the equivalent permissions bound before install: the operator's, and the pre-install webhook certificate hook's, which blocks the release if it cannot reach its secret and the webhook configurations. Setting webhook.certManager.enabled removes that hook. |
| rbac.namespacedRulesAsClusterRole | bool | `false` | Render the manager's namespaced rules once, as a ClusterRole named `<fullname>-manager-namespaced-role`, and create no Role or RoleBinding in the watched namespaces, so the release can be installed before they exist. Each watched namespace then needs a RoleBinding to that ClusterRole for the operator's ServiceAccount, created by whoever owns the namespace (the install notes print it); until every one exists the manager cannot sync its caches and does not start reconciling. Cannot be combined with `rbac.clusterWide`. |
| rbac.serviceAccount.annotations | object | `{}` | Annotations to add to the service account |
| rbac.serviceAccount.automount | bool | `true` | Automount service account token for the server service account |
| rbac.serviceAccount.create | bool | `true` | Specifies whether a service account should be created |
| rbac.serviceAccount.name | string | `""` | The name of the service account to use. If not set and create is true, a name is generated using the fullname template If set to "default", no ServiceAccount will be created and the default one will be used |
| replicaCount | int | `1` | Set number of pod replicas |
| resources.limits.cpu | string | `"500m"` | seaweedfs-operator containers' cpu limit (maximum allowed CPU) |
| resources.limits.memory | string | `"500Mi"` | seaweedfs-operator containers' memory limit (maximum allowed memory) |
| resources.requests.cpu | string | `"100m"` | seaweedfs-operator containers' cpu request (how much is requested by default) |
| resources.requests.memory | string | `"50Mi"` | seaweedfs-operator containers' memory request (how much is requested by default) |
| securityContext.allowPrivilegeEscalation | bool | `false` |  |
| securityContext.capabilities.drop[0] | string | `"ALL"` |  |
| securityContext.readOnlyRootFilesystem | bool | `true` |  |
| securityContext.runAsNonRoot | bool | `true` |  |
| service.port | int | `8080` | port to use for Kubernetes service |
| service.portName | string | `"http"` | name of the port to use for Kubernetes service |
| serviceMonitor.additionalLabels | object | `{}` | Used to pass Labels that are used by the Prometheus installed in your cluster to select Service Monitors to work with |
| serviceMonitor.enabled | bool | `false` | Enable or disable ServiceMonitor for prometheus metrics |
| serviceMonitor.honorLabels | bool | `true` | Specify honorLabels parameter to add the scrape endpoint |
| serviceMonitor.interval | string | `"10s"` | Specify the interval at which metrics should be scraped |
| serviceMonitor.scrapeTimeout | string | `"10s"` | Specify the timeout after which the scrape is ended |
| tolerations | list | `[]` |  |
| watchNamespaces | list | `[]` | Namespaces the operator is restricted to. Defaults to the release namespace: the operator gets a per-namespace Role in each listed namespace plus a small ClusterRole limited to the cluster-scoped reads the controllers still need (namespaces, storageclasses), and is started with `--watch-namespaces`; the admission webhooks see only these namespaces too. Set `rbac.clusterWide: true` instead to watch and reconcile every namespace with one ClusterRole that can read and write every Secret in the cluster. Leader-election leases are already covered by the chart's dedicated Role in the release namespace. |
| webhook.certManager.enabled | bool | `false` | Use cert-manager to provision the webhook TLS certificate instead of the built-in certgen Jobs. Requires cert-manager to be installed in the cluster. When enabled the certgen Jobs and their RBAC are not created. |
| webhook.certManager.issuerRef | object | `{}` | Point the webhook serving Certificate at an existing Issuer or ClusterIssuer instead of the self-signed Issuer created by default. The issuer must populate ca.crt in the issued secret so cert-manager can inject the CA into the webhook configurations; CA, Vault, and self-signed issuers do, ACME issuers such as Let's Encrypt do not. |
| webhook.certgen.registry | string | `"registry.k8s.io"` |  |
| webhook.certgen.repository | string | `"ingress-nginx/kube-webhook-certgen"` |  |
| webhook.certgen.tag | string | `"v20231011-8b53cabe0"` |  |
| webhook.enabled | bool | `true` | Enable or disable webhooks |
| webhook.initContainer | object | `{"image":"curlimages/curl:8.8.0"}` | Configuration for webhook certificate jobs |
| webhook.initContainer.image | string | `"curlimages/curl:8.8.0"` | Image for webhook readiness check init container |
| webhook.podSecurityContext | object | `{"fsGroup":65532,"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}}` | Pod security context for webhook jobs ref: https://kubernetes.io/docs/tasks/configure-pod-container/security-context/ |
| webhook.securityContext | object | `{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true,"runAsNonRoot":true}` | Container security context for webhook jobs |

