# Passive mode without KEDA

- **Status:** implemented (issue #487, PR #589).
- **Problem:** passive mode scales nothing, yet it needs KEDA. Discovery is
  the KEDA call ([KEDA-driven discovery](../plans/engine/keda-driven-discovery.md)):
  a variant exists only once KEDA has called the external scaler about its
  ScaledObject. Without KEDA the controller warns and manages nothing, and
  the one manifest does not apply, because it holds a `keda.sh` kind. A trial
  is kept out of every cluster that runs another autoscaler, or none.
- **Decision:** when the KEDA ScaledObject CRD is absent, the controller
  registers labelled Deployments and LeaderWorkerSets itself, and every
  model is passive. When KEDA is present, nothing changes, unless the
  `keda` setting forces the path without KEDA (section 1a).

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

A controller that found KEDA absent asks discovery again every minute, on
every replica (`crd.KEDAProber`). Once the group-version lists
`ScaledObject`, it logs `KEDA is installed now` and ends, and the kubelet
restarts it on the KEDA path, as it does for a setting read only at start.
This covers a KEDA installed later and a CRD still being established at
start, which reads as a 404. An error changes nothing: the controller stays
passive until a probe can tell.

It is a restart, not a switch in place, because the KEDA path is chosen at
start in more than one place: whether the scaler serves mutual TLS, and
whether the controller writes KEDA's copy of the client certificate. A
switch in place would leave the scaler on plaintext while KEDA dials it
with the certificate.

## 1a. Forced: the `keda` setting

The setting `keda` (settings ConfigMap; `LLMSM_KEDA` in the environment or
`config.yaml`; read at start) is `auto`, the default, which is section 1,
or `absent`, which takes this proposal's path on a cluster that serves
KEDA: passive mode on a cluster whose KEDA scales other things. Any other
value stops the start, from the settings ConfigMap as from `LLMSM_KEDA`,
since falling back to `auto` would take the KEDA path. With `absent`
(`config.ResolveKEDA`):

- discovery is not asked, and no `crd.KEDAProber` runs, so nothing
  restarts the controller onto the KEDA path;
- the external scaler refuses every call with `FailedPrecondition`
  (`scaler.Server.Refuse`), before it registers anything or reads a
  ScaledObject, and logs each ScaledObject once;
- no ScaledObject, TriggerAuthentication or KEDA copy of the client
  certificate is read or written; the KEDA HPA repair does not run
  (`KEDA_HPA_REPAIR` on is logged as an error), and no ScaledObject plan
  is written;
- a labelled workload that a ScaledObject also scales is refused, not
  registered: two owners of its replicas. The source finds them from the
  HPAs KEDA built, whose controlling owner is a ScaledObject
  (`hparepair.ScaledObjectTargets`), so it reads HPAs, never a
  ScaledObject. It logs the refusal once per change and records a
  `SecondReplicaOwner` Warning event on the workload. A ScaledObject KEDA
  has built no HPA for is not seen: one paused or not reconciled yet,
  or one whose only trigger is this scaler, since KEDA (2.21) builds no
  HPA while every scaler of a ScaledObject refuses its metric spec, and
  then does not scale that workload either. The HPAs are listed only in a
  namespace whose pass lists a labelled workload the controller manages,
  once per pass; on a cluster-scoped install, one list, or none while no
  workload is labelled. A failed HPA list (Forbidden,
  a timeout) is never read as "no ScaledObject": it is logged once, and
  that namespace's pass is a failed list, which registers nothing new and
  keeps the workloads registered before for 30 minutes;
- the start logs `KEDA path: absent, forced by the keda setting`, with
  `"how": "forced"` (`detected` or `assumed` with `auto`); `kedaAbsent`
  and the in-controller `keda.crd` (`not used: the keda setting is
  absent`, read from nothing) say so, and the other `keda.*` checks do
  not apply.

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
- **Reads:** every 30 s, on the leader, one LIST per kind in each readable
  watched namespace, or one cluster-wide LIST per kind on a cluster-scoped
  install (the one manifest included), filtered by the managed namespaces
  when the `watchNamespaces` setting names some. With the label selector, metadata only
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
  unlabelled, is forgotten on the next successful list of its namespace,
  and one whose namespace is no longer scanned or managed on the next pass.
  A failed list keeps the entries live for 30 minutes after their last
  successful list (`WorkloadKeepOnListFailure`), refreshing them each pass;
  then it logs once per entry, and the entry expires at the registry's
  5-minute TTL. A Deployment and a LeaderWorkerSet of one name in one
  namespace share the entry key: the Deployment is registered, and the
  LeaderWorkerSet is reported.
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

The setting is accepted: `scaling-manager-admin.sh set passive=false` on a
cluster without KEDA succeeds, and the refusal shows only in the
controller log and in the preflight below.

With `--self-check-interval` (the one manifest), the in-controller
preflight reads `keda.crd` as `absent: passive only`, a PASS, while every
registered model is passive, and skips `keda.version`,
`keda.networkpolicy` and `keda.mtls`. While the configuration sets a
registered model active, `keda.crd` FAILs naming it, and `ready` says so.
The preflight Job cannot tell which models will be active, and FAILs
`keda.crd` on an absent CRD as before.

To switch a model to active: install KEDA (the controller restarts itself
on the KEDA path, section 1), apply KEDA's side
(`scaling-manager-admin.sh upgrade` without `--no-keda`), and give the
workload a ScaledObject with the scaler's trigger. The labels and
annotations can stay; they are not read while KEDA is present.

Nothing else changes for a passive model: the mode is `hold` (no foreign
trigger), and the writes passive mode skips are skipped. KEDA's copy of the
scaler's client certificate is not written, since KEDA's namespace is not
there.

## 5. RBAC

The controller's role grants `get`, `list` and `watch` on
`deployments` and `leaderworkersets` already
(`config/base/rbac/manager-clusterrole.yaml`,
`config/components/tenant-installable/manager-role.yaml`, and the release
files rendered from them). The source uses `list` only. The forced path's
second-owner check (section 1a) adds `list` on `horizontalpodautoscalers`
to the same two roles; it is read only on that path.

## 6. The install

- `scaling-manager.yaml` holds no `keda.sh` object. The
  ClusterTriggerAuthentication moves to `scaling-manager-keda.yaml`, KEDA's
  side, which a cluster without KEDA does not apply.
  `hack/check-manifest-install.sh` asserts it, with a negative control.
- `scaling-manager-admin.sh install|upgrade|uninstall --no-keda` skips KEDA's
  side and the ScaledObject delete.
- `scaling-manager-admin.sh install --keda-absent` writes `keda=absent`.
  `upgrade` with neither `--no-keda` nor `--keda` reads `keda` from the
  settings first: `absent` skips KEDA's side and says so; `auto`, no key or
  no settings ConfigMap applies it. A read that fails (Forbidden or not), or
  another value, stops it before anything is applied, naming the permission
  and both flags: it is never read as `absent`.
  `hack/check-admin-upgrade-keda.sh` checks each case, and breaks a copy of
  the script one rule at a time.
- `make deploy-scaling-manager SCALER_BACKEND=none` already installs without
  KEDA.

## 7. Tests

- Unit: the detection (lists `ScaledObject`, 404, served without the kind,
  Forbidden, timeout, other error); the probe (restarts only on a proof);
  `ResolvePassive` forced, with `passive: false` refused; the source
  (registers, bounds, a bad annotation, removal, a failed list keeps
  entries past the TTL up to its bound, one name of two kinds, a namespace
  out of scope); the preflight (`absent: passive only`, a model set
  active, the Job).
- envtest, with no KEDA CRD: the detection says absent; the source registers
  a labelled Deployment and forgets it when unlabelled.
- kind e2e, `make test-e2e-no-keda-with-setup`
  (`test/e2e/passive_no_keda_test.go`): a cluster with no KEDA, the
  controller installed with `SCALER_BACKEND=none`; a labelled model is
  registered, `llmsm_passive_mode{mode="hold"}` and `llmsm_desired_replicas`
  are published for it, and its replica count does not move. The
  in-controller preflight fails `keda.crd` while the model is set active,
  and passes it once the model is set passive.
- The existing e2e suites run with KEDA and cover "nothing changes".
- Forced (section 1a): unit tests for the setting (an invalid value
  refused), `ResolveKEDA` forced while the CRD is served and `auto`
  unchanged, the scaler's refusal, the second-owner refusal and its HPA
  read, and `keda.crd`. kind e2e with KEDA installed
  (`test/e2e/passive_keda_forced_absent_test.go`, labels `passive` and
  `keda-forced-absent`, run with the passive specs): the controller
  restarted with `LLMSM_KEDA=absent` registers a labelled model passive,
  refuses a labelled model a ScaledObject (this scaler's trigger and a
  foreign one, so that KEDA builds its HPA) also scales with a
  `SecondReplicaOwner` event, refuses KEDA's calls, and never restarts
  onto the KEDA path (the container's restart count does not move).
