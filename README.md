# Lab Sample Pipeline

A multi-service app for learning Kubernetes, modelled on a lab workflow instead of a voting app.

```
                 Ingress (Traefik)
          intake.localhost   results.localhost
                 │                    │
                 ▼                    ▼
   ┌─────────────────────┐   ┌──────────────────┐
   │ intake  (Python)    │   │ results (Node)   │
   │ reception registers │   │ live dashboard   │
   │ samples   ×2 pods   │   │                  │
   └───┬─────────────┬───┘   └────────▲─────────┘
       │ INSERT      │ LPUSH          │ SELECT
       ▼             ▼                │
 ┌───────────┐  ┌──────────┐          │
 │ postgres  │◀─┤  redis   │          │
 │  (LIMS)   │  │ (queue)  │          │
 │ + volume  │  └────┬─────┘          │
 └─────▲─────┘       │ BRPOP          │
       │      ┌──────▼──────────┐     │
       └──────┤ analyzer (Go)   │     │
      UPDATE  │ 1 pod = 1       │     │
      results │ instrument  ×N  │     │
              └─────────────────┘     │
       postgres ──────────────────────┘
```

1. **intake** gives the sample a code (`S-261205-A3F9C1`), stores it as `queued`, and puts a job on the Redis queue.
2. **analyzer** pods compete for jobs. Each one marks the sample `running`, simulates a 2–6 s instrument run, then writes the results (values, reference ranges, H/L flags) as `completed`. About 5% fail QC.
3. **results** shows the status counts, the latest results, and how many samples each instrument (pod) processed.

## Run it

```bash
./build.sh                    # build images and import into k3s (asks for sudo)
kubectl apply -f k8s/         # deploy everything
kubectl -n lab get pods -w    # watch it come up (Ctrl-C when all are Running/Ready)
```

Open http://intake.localhost and http://results.localhost. The intake API docs (FastAPI/Swagger) are at http://intake.localhost/docs.

If those hostnames don't load, port-forward instead:
`kubectl -n lab port-forward svc/intake 8000:80` and `kubectl -n lab port-forward svc/results 3000:80`.

Remove everything, including the database volume, with `kubectl delete namespace lab`.

## Where each Kubernetes concept is used

| Concept | File | Why it's used here |
|---|---|---|
| Namespace | `00-namespace.yaml` | Keeps the app isolated and lets you delete it all at once |
| ConfigMap / Secret | `01-config.yaml` | One config shared by all services, kept out of the images |
| StatefulSet + PersistentVolume | `10-postgres.yaml` | The database keeps its data across pod restarts |
| ConfigMap as a file | `10-postgres.yaml` | The schema is mounted into Postgres's init directory |
| Deployment | `11`, `20`, `21`, `22` | Stateless services you can scale and roll |
| Service (ClusterIP) | `11`, `20`, `22` | Stable DNS names (`redis`, `postgres`) in place of changing pod IPs |
| Headless Service | `10-postgres.yaml` | Normal pairing with a StatefulSet |
| *No* Service | `21-analyzer.yaml` | Workers that only connect outward don't need one |
| Liveness vs readiness probes | `20-intake.yaml` | Restart a stuck pod vs stop sending it traffic |
| Graceful shutdown | `21-analyzer.yaml`, `main.go` | The analyzer finishes its current sample before exiting |
| Resource requests/limits | all | The scheduler uses them, and they stop one pod starving others |
| Ingress | `30-ingress.yaml` | Hostname-based routing from outside the cluster |
| Job | `jobs/sample-batch.yaml` | A one-off task that runs to completion |

## Experiments (this is where you learn)

Keep the results dashboard open while you do these.

**1. Horizontal scaling: add instruments.**
```bash
kubectl create -f k8s/jobs/sample-batch.yaml         # 80 samples arrive (run it again for another batch)
kubectl -n lab scale deployment analyzer --replicas=6
```
Watch the `queued` count drain faster and new instruments appear in the table. Scale back to 1 and see the backlog grow.

**2. Load balancing.** Refresh http://intake.localhost a few times. The footer changes between the two intake pods.

**3. Self-healing.** Delete a pod and watch the Deployment replace it:
```bash
kubectl -n lab delete pod -l app=analyzer --wait=false
kubectl -n lab get pods -w
```

**4. Persistence.** Delete the database pod. The StatefulSet recreates it with the *same* volume, and all results are still there:
```bash
kubectl -n lab delete pod postgres-0
```

**5. What is *not* persistent.** Submit a batch, scale analyzers to 0, then delete the Redis pod. Queued samples stay `queued` in Postgres forever because their jobs were lost with Redis's memory. How would you fix that? (Ideas: a Redis PVC with AOF enabled, or a reconciler that requeues stale `queued` rows.)

**6. Readiness in action.** Scale Postgres to 0 and look at the intake pods:
```bash
kubectl -n lab scale statefulset postgres --replicas=0
kubectl -n lab get pods        # intake shows 0/1 READY but is NOT restarted
kubectl -n lab scale statefulset postgres --replicas=1
```

**7. Graceful shutdown.** Run `kubectl -n lab logs -f deploy/analyzer` while scaling analyzers down. Pods log that they're going offline after finishing their current sample.
*Bonus:* scale down in the middle of a run and look for samples stuck in `running`. With the current Redis BRPOP, a pod killed mid-sample drops that job. Real queues use acknowledgements to handle this.

**8. Rolling update.** Change the run time in `analyzer/main.go`, then:
```bash
./build.sh analyzer
kubectl -n lab rollout restart deployment analyzer
kubectl -n lab rollout status deployment analyzer
```

**9. Look inside.**
```bash
kubectl -n lab exec deploy/redis -- redis-cli LLEN assay-queue
kubectl -n lab exec -it postgres-0 -- psql -U lab -d lab -c "select status, count(*) from samples group by 1"
kubectl -n lab exec deploy/intake -- getent hosts postgres redis   # service DNS
```

## Next steps once this feels comfortable

- Package the `k8s/` folder as a **Helm chart** or **Kustomize** overlays (dev vs prod).
- **Autoscale** analyzers on queue length with [KEDA](https://keda.sh). CPU-based HPA won't work, because analyzers are mostly idle while waiting.
- Add **NetworkPolicies** so only intake and analyzer can reach Redis.
- Push images to a registry instead of `k3s ctr images import`.
