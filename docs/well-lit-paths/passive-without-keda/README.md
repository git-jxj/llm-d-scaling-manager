# Watch your models without KEDA

Run the scaling manager beside whatever sizes your models today, on a
cluster with no KEDA, or with a KEDA you do not want it to touch. It reads
the same metrics, publishes what it would run, and moves no replica count.
You compare its figures with yours before you decide to hand it a model.

**Maturity:** **Experimental**. New in v0.14.0. End-to-end suites cover it
in CI; no benchmark run has been made on it.

## When to take it

- You want the controller's figures, and the
  [capacity panel](../capacity-panel/)'s live view, before KEDA is
  installed, or on a cluster where it will not be.
- KEDA is installed but serves another autoscaler, and the scaling manager
  must not read or change its ScaledObjects. Force this path with the `keda`
  setting set to `absent` ([below](#force-it-on-a-cluster-that-has-keda)).

## When not to take it

- You want the scaling manager to scale. A model cannot be active on this
  path: one set active is refused and stays passive. Take
  [the saturation path](../scale-on-saturation/) instead.
- KEDA already scales the model, and you want the scaling manager's view of
  the same ScaledObject. Add its trigger beside yours instead, the `observe`
  mode of [Try it in passive mode](../../guides/try-in-passive-mode/README.md#3-register-the-models)
  ("Scaled by KEDA").

## Start here

Every step is in [Try the scaling manager in passive mode](../../guides/try-in-passive-mode/).

1. Cluster admin: [install the controller](../../guides/try-in-passive-mode/README.md#1-install-the-controller), passive as shipped.
   With the one-manifest install, pass `--no-keda` on a cluster without
   KEDA, or `--keda-absent` on a cluster that has it
   ([Install with kubectl](../../guides/kubectl-install/README.md#cluster-admin)).
2. [Check it is passive](../../guides/try-in-passive-mode/README.md#2-check-it-is-passive).
3. Namespace owner: [label each model's workload](../../guides/try-in-passive-mode/README.md#3-register-the-models)
   ("No KEDA in the cluster"): the `observe` label, the model ID and the
   replica bounds as annotations.
4. [Check each model is passive](../../guides/try-in-passive-mode/README.md#1-check-each-model-is-passive)
   and [compare what it would run with what runs](../../guides/try-in-passive-mode/README.md#2-compare-what-it-would-order-with-what-runs).

To leave this path, install KEDA (or set `keda` back to `auto`), apply
KEDA's side with `scaling-manager-admin.sh upgrade`, and give each model a
ScaledObject, as step 3 of the guide says. To remove the install, see the
guide's [Cleanup](../../guides/try-in-passive-mode/README.md#cleanup).

## What it costs

- No accelerators, and no replica count moves.
- The controller lists the labelled Deployments and LeaderWorkerSets in
  each managed namespace every 30 seconds.
- No model can be active. A model set active logs `Active refused`, and,
  on the one-manifest install, the controller's preflight fails `keda.crd`
  until it is set passive again.
- When KEDA appears (the `keda` setting `auto`), the controller restarts
  itself onto the KEDA path within about a minute. Nothing else restarts.

## Force it on a cluster that has KEDA

The `keda` setting chooses the path at start
([configuration](../../reference/configuration.md)):

| Value | What the controller does |
| --- | --- |
| `auto` (default) | Takes this path only when KEDA's ScaledObject CRD is not served. |
| `absent` | Takes this path even where KEDA is installed. It reads and writes no ScaledObject, refuses every call KEDA makes to its scaler, and never restarts onto the KEDA path. |

Set it with `scaling-manager-admin.sh install --keda-absent`, with
`keda: absent` in the settings ConfigMap, or with the `LLMSM_KEDA=absent`
environment variable, then restart the controller. Any other value stops
the controller from starting.

What it costs on top:

- The controller lists the HorizontalPodAutoscalers in each managed
  namespace, to find a labelled workload that a ScaledObject also scales.
  Such a workload is not registered: the log says `two owners of its
  replicas`, and the workload gets a `SecondReplicaOwner` event. The `list`
  permission on `horizontalpodautoscalers` is in the v0.14.0 roles
  ([upgrade note](../../reference/upgrade-and-uninstall.md#upgrading-from-v0131-to-v0140)).
- `scaling-manager-admin.sh upgrade` reads the setting from the settings
  ConfigMap and skips KEDA's side. Set through `LLMSM_KEDA` instead, it
  cannot be read there: pass `--no-keda` to `upgrade` and `uninstall`
  ([Upgrade and rollback](../../guides/kubectl-install/README.md#upgrade-and-rollback)).

## How it is tested

- `make test-e2e-no-keda-with-setup` (`test/e2e/passive_no_keda_test.go`,
  label `no-keda`, CI job `e2e-tests-no-keda`): a kind cluster with no
  KEDA. A labelled model is registered, stays passive with active refused,
  and its replica count does not move.
- `test/e2e/passive_keda_forced_absent_test.go` (labels `passive` and
  `keda-forced-absent`, in CI job `e2e-tests-passive`): `LLMSM_KEDA=absent`
  on a cluster that has KEDA. It also checks the second-owner refusal and
  that KEDA's calls are refused.
- `hack/check-manifest-install.sh` and `hack/check-admin-upgrade-keda.sh`, in
  `make lint-deploy-scripts`: the one manifest holds no KEDA object, and
  `upgrade` decides on KEDA's side from the setting.
- Not covered: a benchmark run, and a move from this path onto KEDA in CI
  (the restart onto the KEDA path is covered by unit tests only).

The suites and how to run them:
[Passive mode without KEDA](../../developer-guide/testing.md#passive-mode-without-keda-own-cluster).
The design: [passive mode without KEDA](../../proposals/passive-without-keda.md).
