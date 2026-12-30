# Installing assure and releases

## Install

The hooks need `assure` on `PATH`, plus the adapter for each language the manifest's `languages`
lists. One line installs `assure` and every adapter at a release tag:

```sh
go install github.com/hello-world-bfree/assure/...@v0.5.2
```

Install the tools the adapters run at the versions your repository pins (`assure tools` lists them):

```sh
assure tools --install-script | sh
```

Run it from the directory that holds `assurance.yaml`, or from the top of the clone for a user-level
manifest. It installs the tools of projects in subdirectories too, such as `agent/` and `web/`.

Then add this repository as a marketplace and install the plugin:

```
/plugin marketplace add hello-world-bfree/assure
/plugin install assure@assure
```

If `assure` is missing or speaks a different hook protocol than the plugin, SessionStart and Stop
show you a message giving the `go install` line for the plugin's version and block nothing, because
the agent cannot fix the install.

### Building from a clone

Changes merged since the last tag reach you only from a clone. Install `assure` and every adapter
from the repository root:

```sh
go install ./...
```

`go install` writes to `go env GOBIN`, or to `$(go env GOPATH)/bin` when `GOBIN` is unset. If
`which -a assure` shows a different `assure` earlier on `PATH`, the old binary keeps running. Set
`GOBIN` to that earlier directory:

```sh
GOBIN="$HOME/go/bin" go install ./...
```

Check that `PATH` finds the adapter for each language the manifest lists, such as
`which assure-adapter-python`. `assure init` lists the adapters it found in its `languages:` line.

## Running locally

```sh
assure evaluate --merge-base-with origin/master
```

## Releases

A tag `vX.Y.Z` on `master` versions `assure`, every adapter, and the plugin together.

- While `X` is `0`, a change to the hook protocol or the adapter protocol ships as a minor release
  (`Y` goes up), never a patch. The hook's protocol check catches a mismatched install when it runs.
- `plugin/.claude-plugin/plugin.json` carries `version` equal to the tag's `X.Y.Z`. The marketplace
  entry carries no `version`.
- Claude Code updates a plugin only when its version changes, so plugin-only edits (skills, docs)
  reach users at the next release.
