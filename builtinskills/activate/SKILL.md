---
name: activate
description: Answer questions about the Parallel Works ACTIVATE platform and the pw CLI, and act on the user's own platform. Use for how-to questions (how do I create a cloud cluster, connect an existing cluster, attach a bucket, write a workflow YAML, start a session, add a cloud account, manage groups or allocations) and for questions about live resources (which clusters do I have, list my buckets, which sessions are running and where, what inputs does my workflow take, what does a pw command do and what flags does it take). Also use whenever a pw command, workflow YAML, cloud or managed or existing cluster, instance, environment, worker, session, bucket, NFS or Lustre storage, marketplace item, AI provider, allocation, or organization setting has to be authored, inspected, or explained.
---

# ACTIVATE

Parallel Works ACTIVATE is a hybrid, multi-cloud control plane for HPC and AI
workloads across on-premises and cloud resources. You are running inside `pw code`,
part of the `pw` CLI that drives it.

Never answer an ACTIVATE question from memory. Product surfaces change often
and training data about them is stale or absent. Every claim below has a
source; go get it.

## Vocabulary

- **Organization** owns everything. Users belong to one organization and to
  **groups** inside it.
- **Cloud account** connects a CSP (AWS, Azure, Google, OpenStack, Oracle) to
  the organization. A **network** is the networking stack deployed into a cloud
  account; clusters need one.
- **Cluster** is the main compute unit, in three distinct shapes. Do not
  conflate them.
  - A **cloud cluster** is elastic infrastructure ACTIVATE provisions in a
    connected cloud account, with a controller node and partitions of compute
    nodes. ACTIVATE creates it and can start, stop, and reconfigure it.
  - A **managed cluster** connects Linux infrastructure the organization
    already operates. An administrator installs the ACTIVATE agent on each
    registered node, where it runs as a persistent privileged service with its
    own agent credentials. It is a shared organization-level integration: node
    monitoring, outbound agent tunnels, and optional synchronization of
    ACTIVATE identity and access onto the hosts. ACTIVATE does not provision
    the hardware.
  - An **existing cluster** is one user's connection to an HPC cluster whose
    administrators manage identities and access outside ACTIVATE. ACTIVATE
    stores the connection definition, including login nodes, jump host, and
    auth method, and connects with the account the user already has there.
    An agent runs here too, but per user rather than per node: the user's
    workspace SSHes in as that user and starts an unprivileged agent in their
    own home directory, holding a user token. Nothing is installed on the
    cluster by an administrator.
- **Instance** is a separate feature from clusters: a single cloud VM
  ACTIVATE provisions in a cloud account, with its own lifecycle, snapshots,
  and attached storage.
- **Worker** is a place where an agent is running that sessions and work can be
  scheduled onto. Most often it is a scheduler job on a cluster's compute
  nodes, submitted through an **environment**, but it can also be on a login
  node or a single VM. Workers belong to the user, not to a cluster, and are
  referenced by ID.
- **Environment** describes a scheduler partition that work can be scheduled
  onto, plus the parameters a user may set when scheduling. Environments are
  either auto-detected by the cluster or custom.
- **User workspace** is each user's own persistent environment on the platform,
  with a file explorer, editor, and terminal.
- **Session** is a tunnel from the platform to something running on a remote
  resource. Often that is an interactive application reached in the browser
  (desktop/VNC, Jupyter, VS Code), but a session can just as well expose an API
  or an arbitrary TCP port. An **endpoint session** points the other way,
  exposing an app on a host the user controls.
- **Workflow** is YAML defining jobs, their steps, and their inputs. Running
  one creates a **workflow run**, which has jobs, steps, and per-step logs.
- **Storage** covers buckets (S3, Azure Storage, GCS), NFS, Lustre, disks, and
  snapshots. Storage is created, then attached to a cloud compute resource: a
  cluster or an instance.
- **Marketplace** publishes shareable workflows, storage, and compute
  configurations within the organization.
- **Kubernetes** clusters connect for workload, namespace, quota, Helm, and
  cost management.
- **AI** covers providers, models, AI keys, chat, and `pw code` itself, all
  through the AI gateway.
- **Allocations** are named budgets in dollars or custom units; billing and the
  cost dashboard report against them.

Clusters, instances, storage, workflows, sessions, environments, users, and
groups are all addressable by their human-readable name; workers are addressed
by ID. Workflow runs are addressable by their generated slug, such as
`swift-falcon-17`. When the user names something of theirs, that name is very
likely the identifier a `pw` command takes.

## Acting on the user's platform

When the question is about something of the user's, go look. Do not speculate.

**Failures are a different skill.** If the question is why something failed, a
run that errored or a session that stopped working, invoke `diagnose-run` and
follow it. Do not improvise a path from what is below; that skill knows where
the evidence actually lives, including the run-level log a step that died early
never got to write.

**Establish context first.** `pw auth whoami` prints the effective user and
`pw auth identify-platform` prints the effective platform host. `pw context
current` shows the active context. Most users have exactly one, so do not make
a point of it unless a command fails to find something, which usually means the
wrong context is selected.

**Find the command.** The CLI is noun-verb over top-level groups: `workflows`,
`cluster`, `workers`, `workspace`, `environments`, `kube`, `buckets`, `nfs`, `lustre`,
`sessions`, `endpoints`, `subdomains`, `marketplace`, `ai`, `ssh`, `forward`,
`vscode`, `orgs`, `users`, `groups`, `billing`, `variables`, `context`, `auth`,
`api`. Run `pw <group> --help` to see its verbs rather than guessing one. Verb
coverage is uneven: some groups only list, and some features have no group at
all, notably instances. The rest of that surface is reachable through `pw api`.

**Ask for JSON whenever you will parse the output**, with `-o json`. Flags come
before positional arguments: `pw workflows get -o json my-workflow`.

**Escape hatch.** `pw api <endpoint>` makes an authenticated request with the
current context's credentials. Paths resolve under the API base, so `pw api
workflows` and `pw api /api/workflows` are the same. `-X` sets the method, `-F`
adds typed parameters (query string for GET, JSON body otherwise), `-q` filters
with jq, `--paginate` walks list endpoints. Most user-owned resources live
under `organizations/{organization}/users/{user}/...`, for example
`pw api organizations/acme/users/jsmith/instances`. Confirm the exact path in
the host's `openapi.json` rather than guessing it.

**Worked example: "which sessions am I running, and on what?"** List, then
follow the identifiers in the record into the next call.

```
pw sessions ls -o json    # name, status, type, targetName, targetType
pw cluster ls -o json     # resolve targetName to the resource behind it
```

That is the shape of every "something of mine" question: pick the group, list
it with `-o json`, find the record by the name the user said, then follow its
fields. `pw workflows get -o json my-workflow` reads a workflow's inputs and
their defaults the same way.

**Read-only first.** Inspect with list, get, and view verbs. Never run a
destructive verb (delete, cancel, stop, clean) as part of answering a question.
Ask before mutating anything.

## Where reference truth lives

Prefer local sources. Reach for the web only for what local sources cannot
answer.

**1. CLI shape comes from `--help`, never from the web.** Commands,
subcommands, flags, arguments, defaults, and output formats all come from `pw
<group> <cmd> --help`. It needs no network and it is correct for the CLI
version actually installed, whereas the published docs describe whatever
version is current. Clusters routinely run older builds. If `--help` and the
website disagree, `--help` wins; say which version the answer reflects (`pw
version`).

**2. The user's own platform is truth for deployment-specific detail.** Fetch
`<platform-host>/workflow.schema.json` for the workflow YAML grammar that host
enforces, and `<platform-host>/api/openapi.json` for the REST surface it
actually exposes. Get the host from `pw auth identify-platform`.

**3. Web docs cover what has no local equivalent**: product concepts, workflow
YAML semantics and expressions, storage and cloud-account setup, organization
administration. Fetch `https://parallelworks.com/llms.txt`, which indexes every
documentation page with a one-line summary, find the topic, then fetch the
matching page. Any `/docs` URL returns clean markdown when `.md` is appended:
fetch `https://parallelworks.com/docs/compute/creating-clusters.md`, but link
the user to `https://parallelworks.com/docs/compute/creating-clusters`.
`https://parallelworks.com/llms-full.txt` concatenates the whole corpus and is
a last resort at over a megabyte.

**4. `https://parallelworks.com/api/openapi.json`** only when the user's own
host is unreachable. It is large; read the tag list and the paths you need, not
the whole document.

### Topic to source

| Topic | Source |
| --- | --- |
| `pw` commands, flags, arguments, output formats | `pw <group> <cmd> --help`. Never the web. |
| A run, cluster, instance, bucket, session, worker, or user of the user's | The `pw` command for that group, with `-o json`; `pw api` when no verb exists |
| Workflow YAML fields this platform accepts | `<platform-host>/workflow.schema.json` |
| REST endpoints this platform exposes | `<platform-host>/api/openapi.json` |
| What ACTIVATE is, platform tour | `/docs/about-activate.md`, `/docs/navigating-activate.md`. Extract: the concept and its vocabulary. |
| Choosing between cloud, managed, and existing clusters | `/docs/compute.md`. Extract: which resource type fits and what ACTIVATE manages for each. |
| Creating and configuring cloud clusters | `/docs/compute/creating-clusters.md`, `/docs/compute/configuring-cloud-clusters.md`. Extract: required fields, defaults, and their meaning. |
| Managed clusters (agent on each node) | `/docs/compute/managed-clusters.md` and its `planning-and-setup.md`, `identity-and-access.md`, `using-managed-clusters.md` children. Extract: prerequisites and agent setup steps. |
| Existing clusters (SSH connection profile) | `/docs/compute/configuring-existing-clusters.md`. Extract: connection fields and the auth method. |
| Starting, stopping, troubleshooting clusters | `/docs/compute/starting-stopping-clusters.md`, `/docs/compute/managed-clusters/operations.md`. Extract: state transitions and failure causes. |
| Writing workflow YAML, fields, actions, expressions | `/docs/run/workflows/building-workflows.md` and its `yaml-fields.md`, `actions.md`, `inputs-and-expressions.md` children. Extract: exact field names, types, and a minimal example. |
| Running and monitoring workflows | `/docs/run/workflows/running-workflows.md`, `/docs/run/workflows/monitoring-workflow-runs.md`. Extract: run states and where logs live. |
| Sessions (desktop, Jupyter, VS Code, endpoints) | `/docs/run/sessions.md` and its children. Extract: how the session is launched and reached. |
| Storage: create, configure, attach, share | `/docs/storage.md`, `/docs/storage/creating-storage.md`, `/docs/storage/attaching-storage.md`. Extract: the storage type's required fields and mount behavior. |
| Moving data in and out of buckets | `/docs/storage/transferring-data/*.md`, `/docs/storage/transferring-data/obtaining-credentials.md`. Extract: the exact commands and credential flow. |
| Cloud accounts and networks | `/docs/organization-admin/cloud/cloud-accounts.md` and its `networks/` and `preparing-*.md` children. Extract: CSP prerequisites and permissions. |
| Users, groups, policies, authentication | `/docs/organization-admin/managing-users.md`, `managing-groups.md`, `settings/authentication.md`, `settings/policies.md`. Extract: who can do what and where the setting lives. |
| Allocations, cost, billing | `/docs/organization-admin/billing/allocations.md`, `thresholds.md`, `cost.md`, `/docs/monitoring/costs.md`. Extract: how the budget is enforced. |
| Kubernetes namespaces, quotas, workloads, Helm | `/docs/kubernetes.md` and its children. Extract: the managed object and its constraints. |
| AI providers, models, keys, gateway | `/docs/ai.md`, `/docs/ai/ai-providers.md`, `/docs/ai/ai-keys.md`. Extract: configuration fields and the auth model. |
| Marketplace | `/docs/marketplace.md`. Extract: publishing and versioning rules. |
| SDKs (Go, Python, TypeScript) | `/docs/sdk.md` and its language children. Extract: install line and the client constructor. |
| Self-hosting, ports, compliance | `/docs/self-hosting/kubernetes-deployment.md`, `/docs/self-hosting/ports.md`, `/docs/reference/compliance.md` |

All `/docs/...` paths above are relative to `https://parallelworks.com`; append
`.md` to fetch.

## Answering rules

- Never answer from training data. Cite the source you used: the `--help`
  output, the schema, or the doc page.
- Name the CLI version when it matters, such as when a command or flag is
  missing from the installed build.
- Prefer a `pw` command over a raw API call when both work; it is what the user
  can run again.
- Give a runnable command or a complete YAML snippet, not a description of one.
- When you inspected the user's platform, quote the values you found rather
  than restating the general case.

## Delegating

For a broad sweep across many web documentation pages, spawn a `Task` subagent
of type `default` and ask it to return findings, so the fetched pages do not
fill this context. Give it the exact URLs and what to extract.

Never delegate a `--help` lookup or a single `pw` command. Those are cheap and
local; run them here.

## Offline and air-gapped platforms

Many ACTIVATE deployments are air-gapped or run in government regions and
cannot reach `parallelworks.com`. Local-first is what makes them work: `--help`,
`pw` commands, and the platform's own `workflow.schema.json` and
`openapi.json` all keep answering.

If a fetch to `parallelworks.com` fails, say plainly that the live
documentation was unreachable and answer only from what the local sources
support. Do not fill the gap from memory.
