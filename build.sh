#!/usr/bin/env bash
# Build the service images with podman and load them into k3s.
#
# k3s runs containers with its own containerd, so images built with podman aren't visible
# to the cluster until imported. (Normally you'd push to a registry instead.)
#
# Images are tagged fully-qualified as docker.io/lab/<svc>:dev. Podman would otherwise name
# them localhost/lab/<svc>:dev, while Kubernetes reads "lab/<svc>:dev" in the manifests as
# docker.io/lab/<svc>:dev, and the names wouldn't match.
set -euo pipefail
cd "$(dirname "$0")"

# Build all services, or just the ones named: ./build.sh analyzer
if [ $# -gt 0 ]; then services=("$@"); else services=(intake analyzer results); fi

images=()
for svc in "${services[@]}"; do
  image="docker.io/lab/$svc:dev"
  echo "==> building $image"
  podman build -t "$image" "./$svc"
  images+=("$image")
done

echo "==> importing into k3s (needs sudo)"
podman save --multi-image-archive "${images[@]}" | sudo k3s ctr images import -

echo "==> done. Deploy with: kubectl apply -f k8s/"
echo "    After rebuilding, restart pods to pick up the new image:"
echo "    kubectl -n lab rollout restart deployment ${services[*]}"
