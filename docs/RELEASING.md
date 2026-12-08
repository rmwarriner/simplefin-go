# Releasing

Releases are built by [GoReleaser](https://goreleaser.com) from
`.goreleaser.yaml` when a `v*` tag is pushed (`.github/workflows/release.yml`).

```sh
git tag -a v0.1.0 -m "v0.1.0"
git push origin v0.1.0
```

The workflow builds binaries for linux/darwin/windows/freebsd × amd64/arm64,
attaches archives and `checksums.txt` to a GitHub release, and generates a
changelog. To try the build locally without publishing anything:

```sh
goreleaser release --snapshot --clean   # output in dist/
```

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
   Check it with `goreleaser check`, then `goreleaser release --snapshot --clean`.
   (GoReleaser is moving formulae to `homebrew_casks`; if `goreleaser check` warns
   that `brews` is deprecated, follow its suggested replacement.)

6. **Tag a release.** The formula appears in the tap, then:
   ```sh
   brew install rmwarriner/tap/simplefin-go
   ```

7. **Update the README** install section to mention `brew install`.
