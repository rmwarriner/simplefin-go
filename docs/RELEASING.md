# Releasing

Releases are automated: pushing a tag that starts with `v` runs
`.github/workflows/release.yml`, which uses [GoReleaser](https://goreleaser.com)
(configured in `.goreleaser.yaml`) to build the binaries and publish a GitHub
release. Nothing is published from a developer machine.

- [Quick reference](#quick-reference)
- [Versioning](#versioning)
- [Before you tag](#before-you-tag)
- [Cutting a release](#cutting-a-release)
- [What the workflow does](#what-the-workflow-does)
- [Checking the release](#checking-the-release)
- [When something goes wrong](#when-something-goes-wrong)
- [Maintaining the pipeline](#maintaining-the-pipeline)
- [Enabling the Homebrew tap (not done yet)](#enabling-the-homebrew-tap-not-done-yet)

## Quick reference

```sh
git switch main && git pull
make lint test                                          # same checks as CI
go run github.com/goreleaser/goreleaser/v2@v2.20.5 release --snapshot --clean
git tag -a v0.1.0 -m "v0.1.0"
git push origin v0.1.0
gh run watch "$(gh run list --workflow Release --limit 1 --json databaseId -q '.[0].databaseId')"
gh release view v0.1.0
```

## Versioning

Versions follow [Semantic Versioning](https://semver.org): `vMAJOR.MINOR.PATCH`.

- **Patch** (`v0.1.1`): bug fixes only.
- **Minor** (`v0.2.0`): new features, or anything that changes user-visible
  behavior. Before 1.0 this includes breaking changes.
- **Major** (`v1.0.0`, `v2.0.0`): breaking changes once the CLI is stable. Treat
  as breaking: changes to command names or flags, to the `simplefin-*`
  metadata keys written into journals, or to the config file format.
  (A Go module `v2+` also needs a `/v2` suffix on the module path in `go.mod`.)
- **Pre-releases** (`v0.2.0-rc.1`, `v0.2.0-beta.1`): any tag with a `-suffix`
  is published as a GitHub *pre-release* (`prerelease: auto` in
  `.goreleaser.yaml`), so it never becomes "Latest".

Tags must be annotated (`git tag -a`) and must start with `v`. Tags that don't
start with `v` don't trigger the workflow.

> **Tags are permanent.** Once a tag has been pushed, the Go module proxy
> (`proxy.golang.org`) may already have cached that version, and the checksum
> database (`sum.golang.org`) records its contents forever. Never move or reuse
> a tag that was pushed. To fix a bad release, publish the next patch version.

## Before you tag

1. **`main` is green.** The latest CI run on `main` passes on Linux, macOS and
   Windows (`gh run list --workflow CI --branch main --limit 1`).
2. **Local checks pass**: `make lint test`. This runs `go vet`, `go mod tidy -diff`,
   gofmt, golangci-lint and the tests. The end-to-end tests check generated
   journals with `bean-check`, `hledger` and `ledger` when they are installed.
3. **The release build works**: run the snapshot build. It performs every step
   except publishing, writes everything to `dist/`, and needs no token:
   ```sh
   go run github.com/goreleaser/goreleaser/v2@v2.20.5 release --snapshot --clean
   ./dist/simplefin-go_darwin_arm64_v8.0/simplefin-go --version   # adjust for your platform
   rm -rf dist
   ```
4. **The working tree is clean**: `git status` shows nothing. GoReleaser refuses
   to release from a dirty tree.
5. **Commit messages read well.** The changelog is generated from the subjects of
   the commits since the previous tag (see below).

## Cutting a release

```sh
git switch main
git pull --ff-only
git tag -a v0.1.0 -m "v0.1.0"
git push origin v0.1.0
```

Tag the commit that CI already tested: tag `main` after it has passed, not a
local commit that was never pushed.

## What the workflow does

`.github/workflows/release.yml` runs on `ubuntu-latest` for every pushed `v*` tag:

1. **Checks out the repository with full history** (`fetch-depth: 0`). GoReleaser
   needs the previous tags to build the changelog. Git credentials are not kept
   on disk (`persist-credentials: false`).
2. **Installs Go** at the version in `go.mod`.
3. **Runs GoReleaser v2.20.5**, which:
   1. Checks that the tree is clean and the tag points at `HEAD`.
   2. Runs the `before` hook, `go mod tidy`. CI's `go mod tidy -diff` check
      makes sure this changes nothing.
   3. Builds `simplefin-go` with `CGO_ENABLED=0` for 8 targets:
      linux, darwin, windows and freebsd, each on amd64 and arm64. The pure-Go
      SQLite driver means no C toolchain is needed. The version is embedded with
      `-ldflags -X …/internal/cli.Version=<version>`, and the leading `v` is
      dropped, so `simplefin-go --version` prints `simplefin-go version 0.1.0`.
   4. Packages each binary as `simplefin-go_<version>_<os>_<arch>.tar.gz`
      (`.zip` on Windows).
   5. Writes `checksums.txt` with SHA-256 hashes of every archive.
   6. Builds the changelog from the subjects of commits since the previous tag,
      oldest first. Subjects starting with `docs:`, `test:` or `chore:` are left
      out, so use those prefixes for changes users don't need to read about.
   7. Creates the GitHub release for the tag (a pre-release for tags with a
      suffix), using the changelog as release notes, and uploads the archives
      and checksums.

**Permissions.** The job has `contents: write`, the minimum needed to create a
release, and uses only the workflow's own `GITHUB_TOKEN`. That token can only
write to this repository and expires when the job ends. No personal tokens or
other secrets are used.

**Supply chain.** Because this job can publish releases, every action is pinned
to a full commit SHA (with the version in a comment), and GoReleaser is pinned
to an exact version. A tag on a third-party action that is moved or compromised
cannot change what runs.

## Checking the release

```sh
gh release view v0.1.0                       # notes and assets
gh release download v0.1.0 -D /tmp/sfg -p '*darwin_arm64*' -p checksums.txt
(cd /tmp/sfg && shasum -a 256 --ignore-missing -c checksums.txt)
tar -xzf /tmp/sfg/simplefin-go_0.1.0_darwin_arm64.tar.gz -C /tmp/sfg
/tmp/sfg/simplefin-go --version

go install github.com/rmwarriner/simplefin-go/cmd/simplefin-go@v0.1.0
simplefin-go --version                       # reports 0.1.0 (from Go's build info)
```

`go install …@latest` may return the previous version for a few minutes while
the module proxy catches up. On macOS, downloaded binaries aren't notarized, so
Gatekeeper may block the first run. `xattr -d com.apple.quarantine simplefin-go`
clears that. `go install` and Homebrew builds aren't affected.

## When something goes wrong

**The workflow failed before creating the release** (for example a build error):

- If it was a temporary problem (a network error or a GitHub outage), re-run it:
  `gh run rerun <run-id> --failed`.
- If the code needs fixing: fix it on `main` and release the **next** version
  (`v0.1.1`). It's tempting to delete and re-push the same tag, but the proxy
  may already have cached it (see [Versioning](#versioning)).

**The release was created but something is wrong** (missing assets, bad notes):

- To fix only the release notes, edit them:
  `gh release edit v0.1.0 --notes-file notes.md`.
- To fix anything about the binaries, publish a new patch version. If the bad
  release would mislead people, mark it:
  `gh release edit v0.1.0 --prerelease` (removes "Latest"), or delete only the
  release and keep the tag: `gh release delete v0.1.0` (no `--cleanup-tag`).

**A re-run fails because the assets already exist**: GoReleaser won't overwrite
uploaded assets. Delete the partly published release (`gh release delete v0.1.0`,
without deleting the tag) and re-run the workflow.

## Maintaining the pipeline

- **Action pins.** Dependabot (`.github/dependabot.yml`) opens a weekly pull
  request that moves the pinned SHAs in both workflows to new releases. Review it
  like code: check the release notes of each updated action.
- **GoReleaser version.** `version: v2.20.5` in `release.yml` is plain text, so
  Dependabot doesn't update it. Bump it by hand now and then, and use the same
  version in the local snapshot command in this file. Check the config against
  the new version first:
  `go run github.com/goreleaser/goreleaser/v2@vX.Y.Z check`.
- **golangci-lint version.** `version: v2.15.0` in `ci.yml` is also updated by
  hand. Keep it close to the version you run locally.
- **Changing `.goreleaser.yaml`**: always run `goreleaser check` and a snapshot
  build before merging, because the release workflow only runs on tags.

## Enabling the Homebrew tap (not done yet)

Once enabled, `brew install rmwarriner/tap/simplefin-go` works and each release
updates the formula automatically.

1. **Create the tap repository**, which must be named `homebrew-tap`:
   ```sh
   gh repo create rmwarriner/homebrew-tap --public \
     --description "Homebrew formulae for rmwarriner's tools"
   ```
   Add a README. GoReleaser creates `Formula/` on the first release.

2. **Create a token that can push to the tap.** The workflow's built-in
   `GITHUB_TOKEN` only works on the repo that runs it, so it cannot push to
   another repo. Create a fine-grained personal access token
   (GitHub → Settings → Developer settings → Fine-grained tokens):
   - Repository access: only `rmwarriner/homebrew-tap`
   - Permissions: **Contents: Read and write**
   - An expiry date you will remember to renew

3. **Store the token as a secret** on `rmwarriner/simplefin-go`:
   ```sh
   gh secret set HOMEBREW_TAP_GITHUB_TOKEN --repo rmwarriner/simplefin-go
   ```

4. **Pass the secret to GoReleaser** in `.github/workflows/release.yml`, under
   the goreleaser step's `env:` (keep the actions pinned to commit SHAs):
   ```yaml
   HOMEBREW_TAP_GITHUB_TOKEN: ${{ secrets.HOMEBREW_TAP_GITHUB_TOKEN }}
   ```

5. **Add the formula config** at the end of `.goreleaser.yaml`, replacing the
   placeholder comment:
   ```yaml
   brews:
     - name: simplefin-go
       repository:
         owner: rmwarriner
         name: homebrew-tap
         token: "{{ .Env.HOMEBREW_TAP_GITHUB_TOKEN }}"
       directory: Formula
       homepage: https://github.com/rmwarriner/simplefin-go
       description: SimpleFIN Bridge client for Beancount, hledger, Ledger, OFX/QFX, QIF and CSV
       license: MIT
       test: |
         system "#{bin}/simplefin-go", "--version"
   ```
   Check it with `goreleaser check`, then do a snapshot build.
   (GoReleaser is moving formulae to `homebrew_casks`; if `goreleaser check` warns
   that `brews` is deprecated, follow its suggested replacement.)

6. **Tag a release.** The formula appears in the tap, then:
   ```sh
   brew install rmwarriner/tap/simplefin-go
   ```

7. **Update the README** install section to mention `brew install`, and add a
   "Homebrew formula updated" item to [Checking the release](#checking-the-release).

With the tap enabled, the release job also holds the tap token. That's another
reason to keep the actions pinned and the token limited to the tap repository.
