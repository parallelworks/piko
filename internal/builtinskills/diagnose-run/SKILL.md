---
name: diagnose-run
description: Find the root cause of a failed ACTIVATE workflow run or a session that stopped working, using the pw CLI. Use when the user gives a run slug such as swift-falcon-17 and asks what happened on it or why it failed or errored, when a run shows error/failed/canceled, or when a session will not open, shows a proxy error, disconnected, or died while the platform still lists it running. Also use for a worker or scheduler job that never started, a session that ended on its own, and questions like why did my jupyter session stop or what killed my run.
---

# Diagnose a failed run or a dead session

Two symptoms, one backbone: a session is usually backed by a workflow run, and
on a scheduler cluster that run is usually backed by a scheduler job. So a
session problem is very often a problem with its backing run or with the job on
the cluster, and section B loops back through section A.

Work read-only. Every command below only inspects. Do not cancel, stop, or
delete anything while diagnosing; propose it in your report and let the user
decide.

## Start here

Get the target. A **run slug** looks like `swift-falcon-17`. A **session name**
comes from `pw sessions ls`. If you were given neither, list and ask:

```
pw workflows runs list -o json --status error
pw sessions ls -o json
```

If the run or session is not found at all, the CLI is usually pointed at a
different platform. Check with `pw context current`, and switch with
`pw context use <name>` or a `--context` flag.

Then pick the path:

- A run reads `error`, `failed`, or `canceled`, or the user hands you a slug and
  asks why it failed, go to **A**.
- A session will not open, shows a proxy error, or died while still listed
  `running`, go to **B**.

---

## A. A workflow run failed

### A1. Read the run

```
pw workflows runs view -o json swift-falcon-17
```

Status, duration, and the job and step tree. Find the step that failed. The
annotations usually name the proximate cause. (`-o text` is the readable form;
the default is an interactive TUI, so always pass `-o json` or `-o text`.)

### A2. Get the structured error

```
pw workflows runs errors swift-falcon-17
```

This is the fastest path to the cause and carries two levels at once:

- **Run level**, a `statusReason` plus run-level annotations. A run can carry a
  failure reason here even when every step log is empty, so always read it.
- **Step level**, `failedJobs[].failedSteps[]` with `logTail`, the last lines
  before the failure, and per-step annotations.

`--tail N` widens the log tail. `logTail: null` is itself a signal, see A4.

### A3. Read the logs

```
pw workflows runs logs --failed swift-falcon-17
pw workflows runs logs --job <job> --step "<step>" swift-falcon-17
pw workflows runs logs --tail 120 swift-falcon-17
```

Steps after the failure log `404 File not found`. That is expected, they never
ran, and it is not a second problem.

### A4. When the step logs are empty, read the run-level log

`view`, `errors`, and `logs` all read each step's own log file. A step that dies
**before it produces any output** has no step log at all: `logs` shows nothing
or a 404, and `errors` shows `logTail: null`. The real error is in the
run-level executor log for the whole run:

```
pw workflows runs logs --run-level swift-falcon-17
pw workflows runs logs --run-level --tail 60 swift-falcon-17
```

This is where connection and executor failures surface, things like an SSH
connection that could not be established or a home directory that could not be
entered. `--run-level` cannot be combined with `--job`, `--step`, or `--failed`.

Never conclude from timing alone that a fast failure was a connection problem.
Read this log and quote it.

### A5. Classify

**Script or logic failure.** The failed step has a real `logTail` or an error
annotation, so it actually ran and then failed. Trace into what the step runs.
`pw workflows get -o json <workflow>` shows the workflow definition: its type,
where its YAML comes from, and its inputs and defaults. A surprising number of
failures come from a default input the run never overrode, so read the defaults
against the values the run actually used.

**Infrastructure or connectivity failure.** The first step fails within seconds,
`logTail` is null, and the step log was never produced. The run never got a
shell on the resource. The run-level log from A4 has the reason. Then check
whether the resource itself was healthy at that moment, and whether sibling runs
from the same period failed the same way, which separates a one-off from a
broad outage.

### A6. Report

State the proximate error with its message, job, step, and duration; the class
and the evidence for it; the root cause and where it lives, whether that is the
workflow's own YAML, the inputs the run used, or the compute resource; and what
would fix it. If something is inferred rather than confirmed, say so and say
what would confirm it.

---

## B. A session stopped working

A session that fails while the platform still shows it `running` almost always
means the thing behind it died and the platform never noticed, so the tunnel
now points at a host and port with nothing listening. That surfaces to the user
as a proxy error.

### B1. Find the session

```
pw sessions ls -o json
```

For the session in question, note `status`, `type`, `remoteHost` and
`remotePort` (the tunnel target), `targetName` and `targetType` (the resource),
`nodeHostname`, `errorMessage`, and `workflowRun.slug` if it is present.
`localPort: 0` is normal for a tunnel session.

`workflowRun` decides where you go next:

- **Present** means the session is workflow-backed. Its slug is the run to
  diagnose, go to B2.
- **Absent** means the session was started directly on a worker, a login node,
  or a single VM. Skip to B3 and look at the worker.

### B2. Inspect the backing run

```
pw workflows runs view -o json <workflowRun.slug>
```

Read the session job's tree and annotations. A monitoring step will usually
name the scheduler job id it is watching. Take that id. A monitoring or
streaming step still in progress is healthy; one that errored means the
resource stopped reporting to the platform, which is itself the finding.

If the run failed outright, run section A on it and stop there. The session
never had anything to connect to.

### B3. Check the worker

```
pw workers ls -o json
pw workers get -o json <worker-id>
```

Status tells you most of it: `queued` means the scheduler job is still waiting,
so nothing is wrong yet, just not ready. `error` carries an `errorMessage`.
`stopped` means it is gone and the session cannot come back. A `connected`
worker whose `lastHeartbeat` is old has lost its tunnel. `unreachable` means a
worker created on its own lost contact while its scheduler job may still run:
its sessions are kept, and it reconnects on its own when contact returns.
`jobSeenAt` is the last time the scheduler showed that job alive; check the job
on the cluster (B4) and the cluster's agent on the login node, which a compute
node without outbound access reaches the platform through.

### B4. Check the job on the cluster

If the resource is a scheduler cluster and you have SSH access, ask the
scheduler what happened to the job:

```
pw cluster ls
pw ssh <cluster> 'squeue -j <jobid>; echo ---; squeue -u "$USER"'
pw ssh <cluster> 'SLURM_TIME_FORMAT="%a %b %-d, %-I:%M %p" sacct -X -j <jobid> --format=JobID,State%24,Start,End,Elapsed,Timelimit,NodeList%10'
```

An empty `squeue` means the job is gone, which is why nothing is listening. The
`sacct` state says why. On PBS use `qstat -fx <jobid>` for the same answer.

You can also go straight to the node behind a worker:

```
pw ssh worker/<worker-id> 'uptime; ls -la ~/'
```

### B5. The common death modes

| Signature | What happened | What to tell the user |
| --- | --- | --- |
| `State=TIMEOUT`, `Elapsed` roughly equals `Timelimit` | The job ran to the walltime it asked for and the scheduler ended it. Working as intended. | Relaunch, and request a longer walltime if the work needs longer. |
| Job ended cleanly, possibly days ago, but the session still lists `running` and its monitoring step errored | The resource stopped reporting to the platform, so the platform never observed the job ending and never marked the session stopped. | The session is a zombie. Stop it and relaunch. |
| `State=CANCELLED`, `Elapsed` far short of `Timelimit`, cancelled by the session owner's own account rather than an admin, with a transient scheduler error in the monitoring step's log just before | The session's own monitor read a momentary scheduler hiccup as the job exiting and cleaned up a healthy job. | Relaunch. If it recurs, this is worth reporting to support with the run slug and job id. |
| Worker `status: error` with an `errorMessage`, or a job that never started | The job was rejected or never scheduled. | Read the message; it is usually a partition, account, or resource-limit problem. |
| A `pw workers wait` step failed with `didn't connect within`, or was stopped by the step's or job's `timeout` | The workflow took a worker still queued (`include-queued: true`), and its job waited in the scheduler longer than the command's `--timeout` (24h by default) or that `timeout`. | Check the job's place in the queue (`squeue -j` or `qstat`), then rerun with a longer `--timeout` (or `--timeout 0` to wait as long as it takes) and a step or job `timeout` that allows it. |

Resolve a cancelling uid before blaming the framework:

```
pw ssh <cluster> 'getent passwd <uid>; id "$USER"'
```

### B6. Report

Say which mode it is, quote the evidence (the scheduler state next to the
walltime, the worker status and message, or the monitoring step's log), and
give the remedy. Be straight about the fact that a dead job cannot be revived:
the remedy is always to clean up and relaunch, with whatever should change the
second time. Note the cluster's timezone when you quote times, so the user does
not read them as their own.

---

## Command reference

Flags come before positional arguments.

```
pw workflows runs view   -o json <slug>        status, job and step tree, annotations
pw workflows runs errors <slug>                statusReason plus failedSteps[].logTail
pw workflows runs logs   --failed <slug>       failed step logs (--job/--step, --tail, -f)
pw workflows runs logs   --run-level <slug>    run-level executor log, when step logs are empty
pw workflows runs list   -o json --status error
pw workflows get         -o json <workflow>    definition, inputs, defaults
pw sessions ls           -o json               status, tunnel target, workflowRun, resource
pw workers ls            -o json               worker status, heartbeat, scheduler job id
pw workers get           -o json <worker-id>
pw cluster ls
pw ssh <cluster> '<cmd>'                       squeue, sacct, qstat on the cluster
pw ssh worker/<worker-id> '<cmd>'              the node running a worker
pw context current
```

Confirm any flag against `pw <group> <cmd> --help` before relying on it. It
reflects the CLI version actually installed, which is the one that will run.
