# Passive mode without KEDA

- **Status:** proposed (issue #487).
- **Problem:** passive mode scales nothing, yet it needs KEDA. Discovery is
  the KEDA call ([KEDA-driven discovery](../plans/engine/keda-driven-discovery.md)):
  a variant exists only once KEDA has called the external scaler about its
  ScaledObject. Without KEDA the controller warns and manages nothing, and
  the one manifest does not apply, because it holds a `keda.sh` kind. A trial
  is kept out of every cluster that runs another autoscaler, or none.
- **Decision:** when the KEDA ScaledObject CRD is absent, the controller
  registers labelled Deployments and LeaderWorkerSets itself, and every
  model is passive. When KEDA is present, nothing changes.

## 1. When it applies

At start the controller asks the API server's discovery for
`keda.sh/v1alpha1` (bounded at 10 s):

| answer | read as | path |
| --- | --- | --- |
| the group-version lists `ScaledObject` | present | KEDA, as today |
| 404 for the group-version, or served without `ScaledObject` | absent | this proposal |
| Forbidden, a timeout, any other error | present | KEDA, as today, with a log line |

An error is read as present on purpose. Taking a Forbidden or a slow API
server for "absent" would turn a scaling cluster passive and silent. Taking
it for "present" keeps today's behaviour, which a restart can correct.

The check runs once, at start, as the CRD checks do today. A KEDA installed
later is used after a restart.

## 2. The registration source

The second source is used only when KEDA is absent. It is the role writer's
pattern (`internal/dsetwriter`, which already registers DisaggregatedSet
roles with no KEDA call), applied to Deployments and LeaderWorkerSets:

- **Selection:** a label, so the API server filters, and an annotation for
  the model, since a model ID with `/` is not a valid label value:

  ```yaml
  metadata:
    labels:
      scaling-manager.llmd.ai/observe: "true"
    annotations:
      scaling-manager.llmd.ai/model-id: meta/llama-70b     # required
      scaling-manager.llmd.ai/scaling-policy: interactive  # optional tier
      scaling-manager.llmd.ai/min-replicas: "1"            # optional, default 1
      scaling-manager.llmd.ai/max-replicas: "8"            # optional, default 10
  ```

  The annotation names are the role writer's: one set of names for both
  sources. A DisaggregatedSet keeps the role writer.
- **Reads:** every 30 s, on the leader, one LIST per managed namespace and
  kind, with the label selector, metadata only
  (`PartialObjectMetadataList`), through the uncached reader. No informer
  and no watch, as with every other discovery read since KEDA-driven
  discovery.
- **Registry:** each workload becomes one entry, as a KEDA call makes one
  (`registry.Observe` and `SetTarget`). The entry is named after the
  workload; its metadata holds `modelID`, `scalingPolicy` and
  `scalingManagerSource: workload-label`; its target is the workload, with
  the bounds above and the workload's labels. The enricher skips it, as it
  skips the role writer's: there is no ScaledObject to read.
- **Removal:** an entry whose workload is no longer listed, deleted or
  unlabelled, is forgotten on the next successful list of its namespace. A
  failed list keeps the entries, as a failed ScaledObject read does.
- **Code:** `registry.WorkloadSource`, in `internal/registry`. No new
  package. The annotation names move to `registry`, and `dsetwriter` keeps
  its constants as aliases.

The namespace's InferencePools were the other candidate. A pool selects
pods, so finding the workload means pods, then owners, then the scale
target: three reads, and a guess when one pool selects two workloads. A
label is one read and states the intent.

## 3. The per-variant policy

It is found the way it is for a ScaledObject. The trigger metadata a KEDA
call carries becomes the annotations above, so the same keys reach the same
code: the per-model scaling-policy entry by model ID, else the tier the
`scaling-policy` annotation names, else the `default` entry. The bounds that
a ScaledObject's `minReplicaCount` and `maxReplicaCount` give come from the
two bound annotations.

## 4. Every model is passive, and active is refused

`config.ResolvePassive` returns passive for every model when KEDA is absent.
When the configuration asks for active (`passive: false`, or the setting),
the source it reports is `noKEDA`, and the steady-state engine logs once per
variant:

    Active refused: KEDA is not installed ... source=noKEDA

The controller status ConfigMap carries `kedaAbsent`, which says the same
for the whole controller. The key is absent when KEDA is present.

To switch a model to active: install KEDA, give the workload a ScaledObject
with the scaler's trigger, and restart the controller. The labels and
annotations can stay; they are not read while KEDA is present.

Nothing else changes for a passive model: the mode is `hold` (no foreign
trigger), and the writes passive mode skips are skipped. KEDA's copy of the
scaler's client certificate is not written, since KEDA's namespace is not
there.

## 5. RBAC

None. The controller's role grants `get`, `list` and `watch` on
`deployments` and `leaderworkersets` already
(`config/base/rbac/manager-clusterrole.yaml`,
`config/components/tenant-installable/manager-role.yaml`, and the release
files rendered from them). The source uses `list` only.

## 6. The install

- `scaling-manager.yaml` holds no `keda.sh` object. The
  ClusterTriggerAuthentication moves to `scaling-manager-keda.yaml`, KEDA's
  side, which a cluster without KEDA does not apply.
  `hack/check-manifest-install.sh` asserts it, with a negative control.
- `scaling-manager-admin.sh install|upgrade|uninstall --no-keda` skips KEDA's
  side and the ScaledObject delete.
- `make deploy-scaling-manager SCALER_BACKEND=none` already installs without
  KEDA.

## 7. Tests

- Unit: the detection (lists `ScaledObject`, 404, served without the kind,
  Forbidden, timeout, other error); `ResolvePassive` forced, with
  `passive: false` refused; the source (registers, bounds, a bad
  annotation, removal, a failed list keeps entries).
- envtest, with no KEDA CRD: the detection says absent; the source registers
  a labelled Deployment and forgets it when unlabelled.
- kind e2e, `make test-e2e-no-keda-with-setup`: a cluster with no KEDA, the
  controller installed with `SCALER_BACKEND=none`; a labelled model is
  registered, `llmsm_passive_mode{mode="hold"}` and `llmsm_desired_replicas`
  are published for it, and its replica count does not move.
- The existing e2e suites run with KEDA and cover "nothing changes".
