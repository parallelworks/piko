# Public read broker

`New(Policy{Registries: true})` permits the two registry prefixes below; `GitHub: true` independently permits the GitHub prefix. The zero policy denies all three. Create a handler per approved command. This package does not open a listener, grant network access to a process, or configure a stock client.

A broker-aware client sends a bodyless origin-form `GET` or `HEAD` to the command's private endpoint (for example `GET /npm/@example%2fwidget`), not to a public host or an HTTP forward proxy. Only these paths are routed:

| Prefix | Destination | Paths below the prefix |
| --- | --- | --- |
| `/go/` | `proxy.golang.org` | `<escaped-module>/@latest`, `<escaped-module>/@v/list`, `<escaped-module>/@v/<canonical-version>.{info,mod,zip}` |
| `/npm/` | `registry.npmjs.org` | `<name>` or `@<scope>%2f<name>` for abbreviated install metadata; `<package>/-/<name>-<version>.tgz` for the tarball (e.g. `/npm/@example/widget/-/widget-1.0.0.tgz`) |
| `/github/` | `api.github.com` | `repos/<owner>/<repo>`, optionally followed by `/releases`, `/releases/latest`, `/releases/<numeric-id>`, or `/releases/tags/<simple-tag>` |

Names are disclosed to the corresponding public service: path selection is outbound communication even though these are reads. A registry may itself contact a package origin on a cache miss; the dial guard controls the broker, not the public service. No queries, credentials, redirects, range requests, VCS, Go checksum service, npm audit/publish, GitHub search, GraphQL, assets or pagination. Go proxy downloads that require a CDN redirect fail; this handler is not a reason to disable checksum verification or enable direct fallback. npm/GitHub metadata remains untrusted JSON and may contain absolute URLs. Those URLs are not broker endpoints. An adapter must map supported registry tarballs to `/npm/...`; the broker never fetches arbitrary links. Client-side artifact integrity checks remain necessary.

This increment has no Linux or macOS stock-client transport. Its HTTP server owner must enforce command-scoped endpoint access, connection/header limits, read/write deadlines and cancellation; call `CloseIdleConnections` on teardown. Per handler: 256 upstream requests, four in flight, 30 seconds per upstream operation, 32 KiB upstream headers, 12 MiB metadata and 16 MiB archives per response.
