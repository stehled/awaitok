# Kubernetes example

Use one replica, Recreate updates and a volume with local SQLite locking
semantics. ReadWriteOnce alone does not prevent concurrent writers on one
node. Never scale this Deployment horizontally. The example pins the public
multi-platform image from commit `6e73280c66f4`. To deploy a different build,
set `image` in `deployment.yaml` to its [digest](../../docs/docker.md#image-tags).
[Back up the database](../../docs/operations.md#upgrade-the-review-database)
before upgrading an existing deployment. That build predates
[presets](../../docs/presets.md), so choose a newer digest before using them.

1. Prepare keys with [setup](../../QUICKSTART.md). From this directory,
   set PRIVATE_KEY to the absolute path of secrets/awaitok-ml-dsa-44 and
   select your target namespace and context. Keep the binary outside Git.
2. Review configmap.yaml. Replace login settings, grants and destination.
   Update the contract pin when its bytes change. Mount each additional
   contract or preset file by adding its key and path to the ConfigMap `items`
   in deployment.yaml. Use a sidecar in the same
   Pod for an outbound tunnel or trusted gateway. Keep the MCP route at
   /mcp on 127.0.0.1:8080 and review on 127.0.0.1:8081.
3. Review the namespace selector for your monitoring system and ensure
   your CNI enforces NetworkPolicy. Only management has a Service.
   Kubelet probes use the Pod IP. No Ingress should forward port 8082.
4. After review, apply individual resources. Do not apply secret.example.yaml.

```sh
kubectl create secret generic awaitok-signing --from-file=awaitok-ml-dsa-44="${PRIVATE_KEY:?}"
kubectl apply -f networkpolicy.yaml -f pvc.yaml -f configmap.yaml -f service.yaml
kubectl apply -f deployment.yaml
kubectl rollout status deployment/awaitok
kubectl exec deployment/awaitok -- /awaitok healthcheck /install/config/deployment.json
```

The sample denies all logins until configured. Restart after config changes.
A failed readiness check removes normal Service traffic but does not stop
an outbound tunnel sidecar. See [production checks](../../docs/production.md)
and [Kubernetes probe semantics](https://kubernetes.io/docs/concepts/workloads/pods/probes/).
