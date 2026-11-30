# Changelog
All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).


## [1.4.1]
### Fixed
- `NodePublishVolume` reported success for a file-backed ext4/xfs volume that the kernel had mounted read-only, so a writable workload started and every write failed with `EROFS`. `mount` falls back to a read-only loop device and superblock when the backing file cannot be opened for writing, and still exits 0. The driver now checks the per-mount and superblock access modes in mountinfo before returning success or growing the filesystem. A writable publish needs both writable; a read-only publish needs the mount itself read-only. A fresh mismatch returns `INTERNAL` and is unmounted, but only after its loop device is confirmed to belong to the requested backing file. An already-published target with incompatible access returns `ALREADY_EXISTS` and stays mounted. Patch contributed with the bug report.
- Raw block volumes had the same failure: `losetup` silently attaches read-only when the backing file is not writable, and an existing loop device was reused for any publish regardless of its mode, so a writable pod could get a read-only device and a `readonly` pod a writable one (a read-only bind of a device node does not block writes). The driver now checks the loop device's kernel access mode. A fresh device in the wrong mode is detached and the publish fails with `INTERNAL`; an existing device in the wrong mode that another pod on the node still uses fails with `FAILED_PRECONDITION`; an unused leftover in the wrong mode is replaced. A repeat publish of a block target in the wrong mode returns `ALREADY_EXISTS`.
- Unpublishing one pod's raw block volume detached the loop device that other pods on the same node were still using for that volume, so their device disappeared the next time it was reopened (for example on a KubeVirt VM restart). The loop device is now detached only when no other publish target on the node is bound to it. A failed publish bind likewise no longer detaches a device it reused.

### Changed
- Operator 0.1.2 deploys driver v1.4.1 and its bundle carries the Hammerspace OperatorHub icon and upgrades from `hammerspace-csi-operator.v0.1.1`.

## [1.4.0]
### Added
- Storage capacity tracking. The CSIDriver now sets `storageCapacity: true` and the provisioner runs with `--enable-capacity --capacity-ownerref-level=1`, publishing a `CSIStorageCapacity` object per StorageClass so the scheduler places `WaitForFirstConsumer` pods against reported free space. Requires the new `csistoragecapacities`, `csinodes` and `statefulsets` grants on the provisioner ClusterRole. Capacity is reported per StorageClass and does not vary by topology segment, so every segment sees the same cluster figure.
- A `liveness-probe` sidecar (`registry.k8s.io/sig-storage/livenessprobe:v2.12.0`) on both the controller StatefulSet and the node DaemonSet. It polls the driver's CSI `Probe` RPC and serves `/healthz` on **host ports 29791 (controller) and 29793 (node)**; the driver containers gained a matching `livenessProbe` so kubelet restarts a wedged driver.
- Red Hat container certification packaging for the driver image: the required `name`/`vendor`/`version`/`release`/`summary`/`description` labels, licenses installed to `/licenses` (where preflight's `HasLicense` check looks), and `make test-image` (`hack/test_runtime_image.sh`), which smoke-tests every runtime tool — `mount.nfs`, `qemu-img`, `mkfs.ext4`/`mkfs.xfs`, `resize2fs`/`xfs_growfs`, `losetup`, `fsfreeze` — plus an ext4 create/grow/fsck cycle in a disposable container.
- `operator/VERSION` as the single source for the Operator's image label and OLM bundle version, which previously defaulted independently in the Makefile and `hack/build_bundle.py` and could silently disagree.

### Changed
- **Liveness ports moved off the upstream default.** Both driver pods use `hostNetwork`, so the `livenessprobe` sidecar's `/healthz` port opens on the node, and the upstream default `9808` collides with other CSI drivers on the same node. The v1.4.0 manifest and the Operator now use `29791` (controller) and `29793` (node). Metrics ports are unchanged (`9090` controller, `9091` node).
- The Operator reports `Degraded=True` (reason `WorkloadFailing`, naming the pod and container) when a driver container is in `CrashLoopBackOff` after three or more restarts, or stuck on `ImagePullBackOff`, `InvalidImageName`, `CreateContainerConfigError` or `CreateContainerError`. Before, any not-ready workload showed `Progressing=True` / `RollingOut` indefinitely, so a crash-looping driver never surfaced as Degraded.
- The driver's CSI `Probe` (polled by the liveness sidecar) no longer logs in to the Anvil and reports process health only, so an Anvil outage or upgrade no longer restarts every driver pod in the cluster. Startup still requires a successful Anvil login.
- **NFS volumes are staged as one NFS mount per volume per node.** Native NFS volumes, and NFS volumes inside a backing share, are now mounted directly at their CSI staging path and bound into each pod. Before, they were binds out of a node-wide mount of the Hammerspace root export at `/var/lib/hammerspace/rootmount`, where kubelet's file-subPath preparation failed with `ESTALE`. A read-only publish is now honoured for NFS volumes. **Upgrading from 1.3.x or earlier: drain each node after updating the plugin**, or a new pod using a volume still mounted the old way on that node is refused until that volume leaves the node. See "Upgrading from 1.3.x or earlier" in `deploy/kubernetes/README.md`.
- The driver image is now built on Red Hat UBI 9 instead of Rocky Linux 9. The storage tools UBI does not carry (`nfs-utils`, `e2fsprogs`, `xfsprogs`, `qemu-img` and their dependencies) are installed from signed public Rocky 9 repositories, with every already-installed UBI package excluded from those repositories and the build failing if a UBI package is replaced or a previously intact RPM file is modified. Ordinary builds still require no Red Hat subscription. See the certification and package provenance notes in `README.md`.
- The Operator's `internal/operator/operands.json` is now generated from `deploy/kubernetes/kubernetes-1.36/plugin.yaml` by `make -C operator generate`, making the manifest the single source of truth. `make -C operator build` regenerates it and `make -C operator test` fails on drift, so an edit to the manifest can no longer silently miss Operator-managed installs.

### Fixed
- File-backed and block provisioning failed with `backing share ... is mounted ... from <Anvil IP>, which is not an NFS server of the current Anvil` once a backing share had been mounted over NFS 4.2. A 4.2 mount made through a data portal lists the Anvil, the 4.2 metadata server, as its server, and the foreign-mount check counted only data portals and floating IPs. The Anvil's management IPs now count as its own NFS servers.
- Snapshot freezing locates the node driver in the controller's installation namespace, including Operator installations in `hammerspace-csi`.
- Invalid CR settings no longer prevent finalizer cleanup during deletion. Secret and StorageClass name schemas now match Kubernetes validation.
- Operator development image defaults and bundle inventory are generated from the canonical deployment manifest; the v1.4.0 manifest uses the matching driver image for capacity publication.
- `make clean` preserves tracked dependency checksums, and `make unittest` excludes live CSI sanity tests by package.
- `GetCapacity` reported `0` bytes for the NFS and raw-block StorageClasses, which — once capacity tracking is advertised — makes the scheduler reject every node with `did not have enough free storage` and leaves those PVCs permanently unschedulable. It selected the volume type from `req.VolumeCapabilities`, but a capacity query carries no `fsType`, so the `fsType != "nfs"` test matched the empty string and sent every class down the file-backed path. That path then read `mountBackingShareName` — empty for both the NFS class and the raw-block class, which sets `blockBackingShareName` — and the resulting `GetShare("")` failure was silently coerced to zero capacity. The volume type is now derived from the StorageClass parameters the call already parses, raw block resolves through `blockBackingShareName`, a backing share that does not exist yet falls back to cluster capacity rather than reporting zero, and genuine `GetShare` errors are returned instead of being masked as "full".
- `GetClusterAvailableCapacity` returned `(0, nil)` when the cluster-state response failed to parse or omitted the capacity field, so a parse failure was indistinguishable from a genuinely full cluster and silently propagated into both `GetCapacity` and the `FREE_CAPACITY` cache that gates `CreateVolume`. The unmarshal error is now returned and a missing value is reported as an error.

## [1.3.0]
### Added
- `objectiveTarget` StorageClass parameter (`share` (default) | `file` | `both`) for file-backed volumes. With the default `share`, CreateVolume skips the per-file objective-set and the Anvil file-visibility poll that only exists to gate it — the backing share already carries the objectives — so provisioning returns as soon as the local `mkfs` completes and the `GET /files` poll storm under concurrency is eliminated. Use `file`/`both` to also apply per-file objectives.
- OpenTelemetry tracing and Prometheus metrics for the driver (`OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER`, etc.); `hs_csi_operation_*` and `hs_csi_anvil_requests_total` instruments across the controller/node RPCs, the file- and share-backed provisioning steps, and every Anvil REST call. See `docs/observability.md`.
- Minimum size gates for file-backed volumes (xfs < 300 MiB, ext4 < 20 MiB rejected) and an `fsfreeze` of the source volume before snapshot for crash-consistent file-backed snapshots.
- `deploy/kubernetes/kubernetes-1.3{4,5,6}/plugin.yaml` — manifests for the currently supported k8s minors, including a host-networked metrics port and OTel env vars.
- `deploy/monitoring/` — importable Grafana dashboard (`hs-csi-driver`), an example VictoriaMetrics/Prometheus scrape config, and a wiring README.
- Unit tests for `objectiveTarget` parsing, the file-backed size gates, the file/share volume-ID discriminator, the Anvil route-template normalization, `MeasureOp`, and the lock-timeout→`codes.Aborted` behavior.
- `LOG_LEVEL` environment variable to set log verbosity (`panic`, `fatal`, `error`, `warn`, `info`, `debug`, `trace`). Unset or unrecognized values fall back to `info`.

### Changed
- **The driver now logs at `info` by default instead of `debug`.** Debug logging was hardcoded, so every deployment logged every Anvil REST call regardless of configuration. Set `LOG_LEVEL=debug` to restore the previous verbosity when troubleshooting.
- Log entries are now emitted as one JSON object per line instead of pretty-printed across multiple indented lines, so log collectors that parse container output line by line (Loki, ELK, CloudWatch) can ingest them.
- Re-leveled 32 log statements so `info` is a usable default. Share create/delete/resize, objective-set, volume publish, and filesystem format are now logged at `info` — previously they were `debug`, so the record of what the driver changed on the Anvil was invisible at any other level. Conversely, per-request tracing, data-portal export probing, and function-entry traces moved to `debug`; the per-request trace line in particular was logged at `info` (and `warn` when no span context was present), so it defeated the purpose of running below `debug`.
- Parallelized file-backed CreateVolume by narrowing the per-backing-share lock, plus `mkfs` tuning (ext4 lazy-init, `mkfs.xfs -K` over NFS). See `docs/file-backed-performance.md`.
- Decide file- vs share-backed structurally from the volume ID instead of a `GetShare` probe that 404s for file-backed sources.
- Task-completion polling uses a fixed 2s/30s-then-4s cadence instead of exponential backoff. See `docs/tunable-retry-parameters.md`.

### Removed
- Dropped `ext3` as a supported file-backed filesystem; `CreateVolume` now rejects `fsType=ext3` with `InvalidArgument` (use `ext4` or `xfs`).

### Fixed
- The backing-share NFS mount/unmount no longer runs under the global `mountRefsMu`. `acquireBackingMount`/`releaseBackingMount` now serialize the mount/unmount with a per-backing-directory lock and reserve the refcount before mounting, so `mountRefsMu` is held only for microsecond map updates. Previously a single slow or hung mount (up to the ~5 min command timeout on a dead portal) held `mountRefsMu` for its whole duration, freezing every concurrent file-backed create/delete — including refcount checks on unrelated shares.
- `releaseBackingMount` no longer holds `mountRefsMu` while calling `UnmountBackingShareIfUnused` (which re-acquires the same non-reentrant mutex via the `mountRefs` refcount check): the volume that dropped the last reference self-deadlocked, wedging all subsequent file-backed provisioning. The decrement now happens under the lock and the unmount runs after releasing it. Caught by live xfs validation (a single file-backed PVC is the exact refcount-1 trigger).
- `acquireVolumeLock`/`acquireSnapshotLock` return `codes.Aborted` on a lock-acquire timeout instead of calling `os.Exit(1)`, which under concurrent load crashed the whole controller.
- Only force-unmount a stale backing-share mount after repeated (not a single) mount-check timeouts, so a slow-but-healthy NFS stat under concurrency can't force-unmount a live shared mount out from under in-flight pods.
- `UnmountBackingShareIfUnused` now honors the `mountRefs` refcount, so a concurrent delete can't unmount a backing share out from under an in-flight `mkfs` (which has no loop device yet).
- Run snapshot `Unfreeze` on a context detached from the gRPC request cancellation, so a cancelled/expired `CreateSnapshot` can't leave the source pod's filesystem frozen.
- `AnvilRoute` collapses `share-snapshots` share/snapshot identifiers to `{id}`, preventing unbounded `hs_csi_anvil_requests_total` metric cardinality.
- Survive a stale/dead backing-share NFS mount (timeout-bounded mount + force-unmount before remount) instead of leaking the lock and wedging serialized provisioning. See `docs/node-unmount-recovery.md`.
- Route file-backed snapshot deletes to the file-snapshot API instead of always calling the share-snapshot delete.
- `NodeExpandVolume` now grows file-backed filesystems using the request's actual mount point (`req.GetVolumePath()`) instead of reconstructing the backing-file path. `xfs_growfs` requires a mount point argument and has no fallback for a backing file, so xfs file-backed expansion previously failed on every attempt. (#72)
- Guarded the `CreateSnapshot` dedup cache (`recentlyCreatedSnapshots`) with its own mutex, independent of the per-snapshot-name lock. The per-name lock only serializes calls for the same snapshot name; concurrent `CreateSnapshot` calls for different names could read/write the shared map at the same instant, which is a fatal, crash-the-process condition in Go. (#73)

### Security
- Hardened the example credential handling in `deploy/kubernetes`: `example_secret.yaml` is now a clearly-marked `<PLACEHOLDER>` template (no committed base64 admin/admin), `kubectl create secret` is documented as the primary path, and a new [`deploy/kubernetes/SECRETS.md`](deploy/kubernetes/SECRETS.md) covers a least-privilege Anvil service account (scoped Hammerspace role instead of a full admin), least-privilege Kubernetes RBAC, Sealed Secrets, and External Secrets Operator / Secrets Store CSI.
- Scoped the `secrets` RBAC grant on the `csi-provisioner` and `csi-node` ClusterRoles (k8s 1.34–1.36 manifests) from cluster-wide `get, list` down to `get` on the single named credential Secret via `resourceNames`. Driver credentials are injected by the kubelet via `secretKeyRef` and need no ServiceAccount access to other Secrets.

## [1.2.9]
### Fixed
- Included share objectives in share create requests instead of applying them with follow-up objective-set calls after provisioning.
- Treated all known terminal task states consistently so failed, halted, cancelled, validation-failed, and resumed tasks stop polling and report failure.
- Fixed Kubernetes 1.29 snapshotter RBAC so the CSI provisioner can update `volumesnapshotcontents/status`.
- Avoided passing StorageClass NFS mount options to local filesystem mounts for file-backed volumes; those options are now only used for the backing NFS share mount.
- Prevented duplicate or conflicting NFS version mount flags by treating both `nfsvers=` and `vers=` as version options, removing them before fallback retries, and passing NFSv3 fallback options as separate mount arguments.
- Honored the StorageClass `fqdn` parameter in deployments without data-portals (e.g. Anvil-only/no-DSX). Previously the resolved FQDN/floating IP was discarded because the mount loops only ran per data-portal, so an empty `data-portals` list caused provisioning to fail with `could not mount to any data-portals`.

### Changed
- Removed the driver-specific `clientMountOptions` StorageClass parameter; CSI node mounts now rely on Kubernetes `mountOptions` / CSI `mountFlags`.
- Snapshot clone tasks now fail immediately when the Hammerspace task fails instead of attempting to resume failed `share-clone` tasks.
- Added `dnsPolicy: ClusterFirstWithHostNet` to the Kubernetes 1.29 plugin manifest for host-networked CSI pods.

### Documentation
- Clarified supported CSI compatibility modes (`CSI_MAJOR_VERSION=1` and `CSI_MAJOR_VERSION=0`).
- Documented Kubernetes compatibility ranges and the legacy CSI v0.3 deployment path.
- Added Kubernetes snapshot/restore examples and self-contained E2E scripts for file-backed, NFS share-backed, and block volume scenarios.

## [1.2.8]
### Added
 - OpenTelemetry Tracing: Integrated OpenTelemetry-based tracing across all API calls using standard W3C traceparent propagation.
 - Injected trace ID into all HTTP headers for REST API communication with Hammerspace.
 - Configured otel.TracerProvider using the hammerspace-csi instrumentation scope for enhanced observability and trace correlation.
 - NFS Root Share Mounting: Introduced support for mounting a root share for NFS-backed volumes.
 - Volumes now use bind mounts from this root instead of individual share mounts per volume.
 - mountBackingShareName Parameter: Added support for mountBackingShareName in the NFS storage class.

 - When specified, the actual NFS volume directories will be created inside this parent share.
 - Improved Logging: Added more detailed log messages throughout the CSI plugin for better operational clarity and troubleshooting.

### Changed
 - Mount Behavior for Volume Types:
   - For NFS volumes, the plugin mounts a single root share once per node and uses bind mounts per volume.

   - For file-backed and block volumes, the CSI driver continues to mount the share defined in the storage class and then perform bind mounts as before.

### Fixed
- Ensured trace ID is not dropped during API retries or chained calls.

### Security
- Reviewed HTTP client configuration for trace propagation compatibility with secure endpoints.

## 1.2.7
### Fixed
- Resolved an issue in `NodeGetVolumeStats` where excessive backend `GetShare` API calls were triggered for NFS volumes, causing SM log flooding. The function now uses `syscall.Statfs` directly on the volume mount path to obtain usage metrics, reducing API load.
- Improved `CleanupLoopDevice` to retry loop device detachment up to 3 times with a 1-second interval, ensuring better reliability when devices are temporarily busy.

### Added
- Introduced support for configurable unmount retry behavior using environment variables (`UNMOUNT_RETRY_COUNT`, `UNMOUNT_RETRY_INTERVAL`), which can be injected via Kubernetes `ConfigMap`.
- Enhanced FIP (Floating IP) selection logic to support **strict round-robin ordering** for multi-portal NFS mounts:
  - The CSI driver now maintains a rotating index to evenly distribute data access across available portal IPs.
  - This reduces hotspotting and improves throughput in clusters with multiple floating IPs.
  - If an FQDN is configured and resolves to a reachable NFS endpoint, it is used directly; otherwise, the round-robin FIP selection is attempted in order.

### Changed
- **Production image**: Replaced CentOS 8 UBI base image with **Rocky Linux 9 UBI** for better long-term support and compatibility with modern Python 3 and security patches.
- **Development image**: Updated `Dockerfile_dev` to use `golang:1.24-alpine`, removed CentOS dependencies, and transitioned to musl-based Alpine packages. Python `hstk` tool is now installed in a virtual environment to comply with PEP 668.


## 1.2.6
### Fixed Bug
- Fixed error where floating IP's is not being used. 

## 1.2.5
### Added
- Fixed error to get volume capability due to change in type fromat. (Fix breaking changes only work with thor2 and above)
- Added List volumes support
- Tested working with go 1.21.3 and k8 v1.27.4

## 1.2.4
### Added
- Fixed error while creating share to track task status.
- Added check for nfs mount before attempting to delete nfs mount volume.
- Update docker dev file to use go lang v:1.21 and gocsi v:1.2.2 

## 1.2.3
### Added
- Updated the deprecated module
- Added url parse to URI string, it was crashing the CSI when share name have % in it
- Added condition to expand volume only when share state is Mounted state 

## 1.2.2
### Added
- Added share name length restriction to 80 characters.
## 1.2.1
### Added
- Removed unnecessary mount option

## 1.2.0
### Added
- Supports online resize of file-backed devices
- Switch to UBI image
- Version update to UBI 8.4

## 1.0.4
### Added
- Support for Portal Floating IPs

## 1.0.3
### Added
- Support for share descriptions

## 1.0.2
### Added
- Support for Hammerspace 4.4.0
- Tested with Kubernetes up until 1.18
- Support for resize for NFS (without remount) and file-backed (requires remount) volumes

## 1.0.1
### Added
- Support for Hammerspace 4.3.0
- Tested with Kubernetes 1.16, 1.17

## 1.0.0
### Added
- Topology key ``topology.csi.hammerspace.com/is-data-portal``
- Ability to set additional metadata tags on plugin created shares and files
- Kubernetes 1.14 deployment manifests

### Changed
- Golang version 1.10 -> 1.12

## 0.1.3
### Added
- Default size (1GB) for file-backed volumes
- Support for filesystems other than nfs for Mount Volumes

### Changed
- Wait for file-backed volumes to exist on metadata server before responded successful for create
- Return error if source snapshot does not exist

### Fixed
- Issue where block volume snapshots may not be properly deleted

## 0.1.2
### Added
- Ability to specify export path prefix to use when mounting to a data portal HS_DATA_PORTAL_MOUNT_PREFIX
- Command execution timeout of 5 minutes
- Support for CSI spec v0.3 (Kubernetes 1.10-1.12)

### Changed
- Combined Kubernetes Deployment yaml files
- HS_TLS_VERIFY defaults to false
- Require HTTPS communication with Hammerspace API

### Fixed
- Set objectives on file for block volumes

## 0.1.1
### Fixed
- Include required CA root certificates in docker image

## 0.1.0
### Added
- Support for CSI spec 1.0
  - Mounted Volumes
    - Create
    - Delete
    - Snapshot
    - Publish/Unpublish
  - Block Volumes
      - Create
      - Create from snapshot source
      - Delete
      - Snapshot
      - Publish/Unpublish
