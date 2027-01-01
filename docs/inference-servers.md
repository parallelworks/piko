# Locally configured inference servers in piko

piko connects directly to named OpenAI-compatible inference servers.
An inference server needs no ACTIVATE registration or login. Its models appear in
`/model` alongside ACTIVATE and Claude Code models, and in the subagent model
picker. Switching models keeps the conversation.

**Server configurations are saved locally for your OS user on the machine
running the session**, in `~/.config/pw/inference-servers.json` (or
`$XDG_CONFIG_HOME/pw/inference-servers.json` when set). ACTIVATE does not store or
synchronize these configurations. Tokens entered with `--api-key` are saved in
that machine's OS credential store; the file contains only credential references.
The inference server itself may run on this machine or another machine.

Run `pw piko inference-servers` on the machine running the piko daemon:

```sh
# Discover models from a local server
pw piko inference-servers add --url http://localhost:8000/v1 lab

# Enter a token securely and save it in the system credential store
pw piko inference-servers add --url https://inference.example/v1 --api-key cluster

pw piko inference-servers list
pw piko inference-servers list --refresh
pw piko -m inference-server/lab/Qwen/Qwen3-Coder
pw piko -p 'Explain the build configuration' -m inference-server/cluster/coder
```

Where `piko` is installed beside `pw`, it runs the same commands:
`piko -m inference-server/lab/Qwen/Qwen3-Coder` is
`pw piko -m inference-server/lab/Qwen/Qwen3-Coder`.

The add command prints the actual local configuration path. When attaching to a
remote session, configure inference servers on the remote host, for example by
signing into that host over SSH and running these commands there. Running them
on your laptop updates your laptop's configuration. Remote sessions use the
session host's saved profiles and credential sources.

These commands configure connections to existing servers. They do not start a
server or create a `pw endpoints` session.

Supply the API base URL, including `/v1` or any deployment path your server
requires. Model IDs are passed to the server unchanged, including slashes;
`inference-server/lab/` is only the local selection prefix.

`native` is the default session backend and runs both ACTIVATE and inference server
models through the PW agent harness. `--backend claude-code` selects the Claude
subscription backend. Without `-m`, a Claude Code session starts on the last
Claude model chosen, or else on the model Claude Code recommends for the
account, named in `/status` and `/model`. `/model` switches among all three
sources in an existing session. `--resume` keeps the session's recorded
inference server model.
ACTIVATE-specific features, including platform notebooks and remote control
through an ACTIVATE platform, still need an ACTIVATE connection.

## Model discovery and fixed lists

Without an explicit model list, PW requests `GET <base URL>/models` with the
inference server's configured credentials and reads the IDs in its `data` array.
Discovered IDs become choices such as `inference-server/lab/Qwen/Qwen3-Coder`.
Where an entry reports its context window, PW reads it from `context_window`,
`max_model_len`, `context_length`, `max_context_length` or `max_input_tokens`,
at the top of the entry or inside its `model_info` or `limits` object. From a
single-model llama-server, which gives none of those, PW reads `meta.n_ctx`, the
window its slots take, and never `meta.n_ctx_train`, the trained maximum, which
is larger than the server takes; an `n_ctx` of 0 leaves the window unknown. A
session sizes its context and compaction by that window instead of the
128,000-token default; a `contextWindow` override still wins.

The daemon caches each server's catalog for five minutes. Opening the picker
uses the cache; Ctrl+R refreshes it. Concurrent requests share a fetch, each
network request has a five-second deadline, and a failure at one server does not
remove other servers' models. After a refresh fails, cached models remain visible
with a warning. Failures are retried after fifteen seconds unless you explicitly
refresh. Changing a URL or credential-source reference invalidates that server's
cache. A successful empty catalog clears the previous list.
`pw piko inference-servers list` performs discovery in the invoking host process;
the picker uses the daemon's cache.

Discovery supplies picker choices, not authorization for inference. You can
select a known model directly or resume its session while discovery is
unavailable. Neither operation requires a successful catalog request; the
window is then unknown until the catalog can be read.

For a server without `/models`, or to restrict selection to a host-controlled
list, supply `--model` (repeatable):

```sh
pw piko inference-servers add --url http://localhost:8000/v1 --model coder --model reviewer fixed
```

A fixed list is used without contacting `/models`, including on refresh, and
only its model IDs may be selected. Runtime requests still use the server's
credentials. Chat completions go to `<base URL>/chat/completions` by default.

## Authentication

Use `--api-key` for token entry without terminal echo and storage in the host's
OS credential store. A piped token is also accepted through stdin; no flag takes
the token itself as a value. The registry stores only a randomly generated
keychain reference. It never stores the token. To rotate an existing profile's
token or move it from an environment variable or file into the credential store:

```sh
pw piko inference-servers auth cluster
```

Each inference or discovery request reads the credential on the host, so a
rotation applies without restarting the daemon. Removing a profile also removes
its saved credential:

```sh
pw piko inference-servers remove cluster
```

If credential cleanup fails after removal or rotation, the command reports the
completed operation and the unused service/account to remove with the host's
credential-store tools.

A timed-out credential save may finish after the CLI exits. The error identifies
its service/account for host-side cleanup; PW also attempts cleanup if the
original save finishes while the process is still running.

If the system store is unavailable or locked, PW reports the failure and does
not silently write the token to a plaintext file. On headless hosts or in CI,
explicitly choose `--api-key-env NAME` or `--api-key-file /absolute/path/to/token`.
All three sources provide an `Authorization: Bearer` token. Omit authentication
flags for an unauthenticated server.

An environment variable must be present in the **host daemon's environment**.
If the daemon is already running when you export a new variable, finish its
active turns and restart it:

```sh
export CLUSTER_INFERENCE_KEY='your-token'
pw piko daemon stop
pw piko -m inference-server/cluster/coder
```

A token file is read again for every request. Keep it private to your host user.
A missing variable, unreadable file, empty token or inaccessible keychain entry
fails the request; it does not fall back to anonymous or ACTIVATE credentials.

Inference server requests use a separate HTTP client. They carry neither ACTIVATE
credentials nor allocation headers. Discovery and inference both refuse
redirects so a response cannot change the configured destination.

## Configuration and model capabilities

Profiles live in the session host user's local
`~/.config/pw/inference-servers.json`, honoring `XDG_CONFIG_HOME`. Hosts that share
your configuration directory, such as a shared home filesystem, read the same
file. CLI writes are atomic and use owner-only file permissions. Edit this file
on the session host to change an existing profile or supply metadata that
`/models` does not reliably describe:

```json
{
  "lab": {
    "url": "http://localhost:8000/v1",
    "modelOverrides": {
      "Qwen/Qwen3-Coder": {
        "name": "Lab coder",
        "contextWindow": 131072,
        "supportsVision": false,
        "reasoningEfforts": ["low", "high"]
      }
    }
  },
  "fixed": {
    "url": "https://inference.example/v1",
    "apiKeyFile": "/home/alice/.config/pw/cluster-token",
    "models": [
      {
        "id": "coder",
        "supportsResponses": true
      }
    ]
  }
}
```

Overrides are keyed by the server's raw model ID. They change metadata without
adding IDs to a discovered catalog. They also apply to fixed lists. Capabilities
can be declared inline in a fixed `models` list; explicit overrides take
precedence.

Set `supportsResponses` to `true` only when that model supports the streaming
Responses API at `<base URL>/responses`. Otherwise PW uses chat completions.
Tool calling is expected by default; declare `supportsTools: false` for a known
chat-only model and use `--no-tools` when starting its session. A context window
the server does not report, and vision support, remain unknown unless
configured; `add --context-window MODEL=TOKENS` (repeatable) saves a window as
that model's override. Only declare reasoning
effort levels your server accepts. Switch models or start a new session after
changing capability metadata.

## Host control

Destinations, credential sources, fixed lists and metadata overrides come only
from the host user's registry. Workspace settings cannot supply or override
profiles, even in a trusted workspace. Discovery responses contribute IDs,
names and context windows; URLs and credential fields in those responses are
ignored.

The daemon returns model metadata and discovery warnings, without server URLs,
tokens or credential references. Configuration and credential management happen
through the local CLI; the daemon exposes no management API for them. Remote
clients select profiles on the host and must satisfy the existing session
remote-control policy. Ordinary agent tool access continues to use the session's
filesystem and shell permissions, including protection of PW config files.

New requests read the current destination and credential source, so removing a
profile prevents further requests to it. An already-running request finishes at
the destination it started with. Removing or renaming a profile also prevents
saved sessions using its old name from running until the profile is restored or
another model is selected. If the daemon predates inference server support,
finish its active turns and restart it with the updated binary before selecting
an inference server model.
