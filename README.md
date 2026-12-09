# nuxbe CLI

Command line for [nuxbe / Flux ERP](https://github.com/Team-Nifty-GmbH/flux-core) instances. It talks to one or several
instances over their API, for scripts, cron jobs and agents that should not need an MCP client.

Most commands are not written by hand: every instance describes what it offers, including its plugins and
customizations, and the CLI turns that into commands. Two instances with different packages therefore show
different commands.

## Install

```sh
brew install team-nifty-gmbh/tap/nuxbe          # macOS, Linux
sudo apt install nuxbe                           # Debian/Ubuntu with apt.team-nifty.com set up
go install github.com/Team-Nifty-GmbH/nuxbe-cli/cmd/nuxbe@latest
```

Binaries for macOS, Linux and Windows (amd64, arm64) are attached to every
[release](https://github.com/Team-Nifty-GmbH/nuxbe-cli/releases).

## Log in

```sh
nuxbe login acme --url https://erp.example.com            # opens the browser (OAuth with PKCE)
echo "$TOKEN" | nuxbe login acme --url https://erp.example.com --token   # personal API token
nuxbe profiles                                             # list profiles, mark the default
nuxbe profiles default acme
```

Profiles (name and URL) live in `~/.config/nuxbe/config.yaml` (`%AppData%\nuxbe` on Windows). Tokens are stored in the
system keychain (macOS Keychain, Secret Service on Linux, Windows Credential Manager), never in the file.
For CI and containers without a keychain, `NUXBE_TOKEN` overrides the stored token and `NUXBE_INSTANCE` picks the profile.

## Use

```sh
nuxbe query "SELECT id, name FROM order_types WHERE is_active = 1"
nuxbe core me
nuxbe tickets list-tickets --state open        # a tool of the instance's tickets MCP endpoint
nuxbe actions ticket                           # actions you may run, filtered
nuxbe action ticket.update --id 42 --state done           # preview: the instance only validates
nuxbe action ticket.update --id 42 --state done --yes     # executes
nuxbe action some.action --data '{"id": 42}'              # any action, generic JSON
```

Global flags:

| Flag | |
|---|---|
| `--json` | print JSON instead of a table |
| `-i, --instance a,b` | run against these profiles (default: the default profile) |
| `--all` | run against all profiles in parallel |
| `-y, --yes` | run a writing command; without it, writing commands only show a preview |
| `--refresh` | reload the commands of the instance first |

## Where the commands come from

- **MCP endpoints.** Each MCP endpoint of the instance (`/nuxbe-mcp`, `/nuxbe-mcp/tickets`, ...) becomes a command group,
  each of its tools a command with flags from the tool's input schema. The root endpoint is the group `core`. Tools not
  marked read only need `--yes`.
- **Actions.** `nuxbe action <name>` runs any Flux action; the actions the instance lists for you become subcommands with
  flags from their validation rules.

Both come from `GET /api/cli/manifest`, provided by the server package
[team-nifty-gmbh/nuxbe-cli-manifest](https://github.com/Team-Nifty-GmbH/nuxbe-cli-manifest). The CLI caches the manifest
per profile and asks with `If-None-Match` on every call, so an unchanged instance costs one `304`. A command that is not
in the cache triggers one reload. Without the package on the instance, only the root MCP endpoint (`core`, `query`) is
available.

## Development

```sh
go test ./...
go run ./cmd/nuxbe --help
```

Releases are built by goreleaser from a `v*.*.*` tag.

## License

MIT
