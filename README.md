# simplefin-go

A command-line client for [SimpleFIN Bridge](https://beta-bridge.simplefin.org) that
keeps plain-text accounting journals up to date and exports common financial formats.

- **PTA sync**: Beancount, hledger, Ledger. It appends only new transactions, upgrades
  pending entries in place when they post, offers to link hand-entered duplicates, and
  categorizes with rules, transfer pairing and your journal's own history.
- **Exports**: OFX 1.02 (SGML), OFX 2.2 (XML), QFX (Quicken), QIF, CSV/TSV, JSON
  (normalized or SimpleFIN's raw JSON), and stateless Beancount/hledger/Ledger output.
- **No config files to edit**: a setup wizard plus `config`, `account` and `rule`
  commands. Per-account sync settings live as metadata on the account directives in
  *your* journal, and the tool writes them for you after showing a diff.
- **Gentle on the API**: a local SQLite cache, a request counter that respects
  SimpleFIN's ~24 requests/day, and 45-day request windows (SimpleFIN caps requests at 90 days and recommends 45).
- Credentials are stored in the OS keychain (macOS Keychain, Secret Service, Windows
  Credential Manager), with a `0600` file as fallback.

## Install

```sh
go install github.com/rmwarriner/simplefin-go/cmd/simplefin-go@latest
```

Prebuilt binaries for macOS, Linux, Windows and FreeBSD are attached to each
[release](https://github.com/rmwarriner/simplefin-go/releases). A Homebrew tap is
planned (see [docs/RELEASING.md](docs/RELEASING.md)).

## Quick start

```sh
simplefin-go setup            # paste a setup token, pick your journal, map accounts
simplefin-go sync --dry-run   # preview
simplefin-go sync             # append to your journal (diff + confirm, backed up first)
```

Exports:

```sh
simplefin-go export -f qfx --account Checking --since 2026-11-01 -o checking.qfx
simplefin-go export -f ofx2 -o all.ofx
simplefin-go export -f qif --since 30d
simplefin-go export -f csv --columns date,payee,amount,status --date-format 01/02/2006 --pending
simplefin-go export -f json-raw            # SimpleFIN's own JSON
```

## How PTA sync works

### Account metadata

Setup (or `account map` / `account set`) writes `simplefin-*` metadata onto your
account directives:

```beancount
2026-01-01 open Assets:Bank:Checking USD
  simplefin-id: "ACT-8f2c…"
  simplefin-pending: TRUE
  simplefin-date: "transacted"
  simplefin-balance: TRUE
```

```hledger
account Assets:Bank:Checking
    ; simplefin-id: ACT-8f2c…
    ; simplefin-pending: true
```

```ledger
account Assets:Bank:Checking
    ; simplefin-id: ACT-8f2c…
    ; simplefin-contra: Expenses:Unknown
```

| Key | Values | Default | Meaning |
|---|---|---|---|
| `simplefin-id` | SimpleFIN account ID | (required) | Maps the account |
| `simplefin-pending` | true / false | false | Include pending transactions (flag `!`) |
| `simplefin-date` | posted / transacted | posted | Which date entries use |
| `simplefin-contra` | account | `Expenses:Uncategorized` | Fallback contra account |
| `simplefin-balance` | true / false | false | Emit balance assertions |
| `simplefin-payee` | payee / description / memo | payee | Payee source |
| `simplefin-payee-clean` | regex | none | Text removed from payees |
| `simplefin-start` | YYYY-MM-DD | open date | Ignore earlier transactions |

Change them with `simplefin-go account set Checking pending=true date=transacted`.

### Imported transactions

Every imported posting carries its SimpleFIN ID, so later runs never duplicate it:

```beancount
2026-12-01 * "Whole Foods" "WHOLE FOODS #123"
  Assets:Bank:Checking                              -45.10 USD
    simplefin-txn: "ACT-8f2c…/TRN-91a…"
  Expenses:Groceries
```

- **Pending → posted**: pending entries are written with `!`. In hledger and Ledger,
  entries with no flag at all also count as pending. When the bank posts them, the
  flag becomes `*` (added if missing), and the date and amount are updated. A
  hand-entered pending or unflagged entry linked to a posted download is marked
  `*` too. Banks often give
  the posted transaction a new ID; that case is matched by account, amount (±25%) and
  date. Pending entries that disappear are reported for review, never deleted.
- **Hand-entered duplicates**: an existing entry on the same account with the same
  amount within `fuzzy_days` (default 4) is offered for linking. Linking adds the
  `simplefin-txn` ID to your entry instead of importing a copy. Non-interactive runs
  skip and report these.
- **Categorization**, in order:
  1. `rule` matches
  2. transfers between your own mapped accounts (opposite amounts within
     `transfer_days`), booked to the clearing account (`Assets:Clearing:Transfers`)
  3. the most common contra account for the payee in your journal
  4. the account's `simplefin-contra`
- **Opening balances**: when mapping creates a new account, setup offers (and
  `account map --opening-balance` adds) an opening balance computed from SimpleFIN's
  balance, so balance assertions hold from day one.
- Beancount journals get `open` directives for any new contra accounts.

### Rules

```sh
simplefin-go rule add 'AMAZON|AMZN' Expenses:Shopping
simplefin-go rule add '^PAYROLL' Income:Salary --sign in
simplefin-go rule add 'SQ \*BLUE BOTTLE' Expenses:Coffee --payee "Blue Bottle"
simplefin-go rule list
simplefin-go rule test "AMZN Mktp US*2X4"
```

## Settings

```sh
simplefin-go config list
simplefin-go config set fuzzy_days 5
simplefin-go config set target ~/finances/imports.beancount
simplefin-go config set qfx.intu_bid 3000
```

Commands that need data (`sync`, `export`, `balances`) download automatically
when the cache is older than `auto_refresh`, which defaults to `4h` (at most about
6 automatic downloads a day, well within SimpleFIN's ~24). Pass `--refresh` or
run `simplefin-go fetch` to download right away.

```sh
simplefin-go config set auto_refresh 8h    # or 90m, 1h30m, off
```

Export-only per-account settings: `account set Visa type=creditcard bank_id=… acct_id=…`.

## Scripting and troubleshooting

**`-y` / `--yes`** accepts every confirmation: writing journal changes, creating
files, deleting a profile. It works before or after the subcommand
(`simplefin-go -y sync`, `simplefin-go sync -y`). It doesn't answer the setup
wizard's questions (pending, balance assertions, …), and it never links possible
duplicates on a guess: with `-y`, those are skipped and reported. Without a
terminal and without `-y`, anything that would write is refused. With `-y` the
diff isn't printed; add `--show-diff` to `sync` to see it.

**`-v`, `-vv`, `-vvv`** (or `-v -v -v`) log to stderr, so stdout stays clean for
exports:

| Flag | Level | What you see |
|---|---|---|
| (none) | WARN | Normal output only |
| `-v` | INFO | Decisions: cache fresh or downloading and why, windows requested, files read and written |
| `-vv` | DEBUG | Why each transaction is new, updated or a possible duplicate; account mappings; HTTP status and timing; credential source |
| `-vvv` | TRACE | Everything: each transaction's categorization, transfer pairs, include resolution, the flags given, and **raw SimpleFIN responses (your financial data)** |

Credentials are never logged at any level.

## Backups

Before every journal write (`sync`, `setup`, `account map/set/unmap`), the files
about to change are copied into a timestamped folder in simplefin-go's config
directory, never next to your journal:

```
~/Library/Application Support/simplefin-go/backups/<profile>/20261208-153000/
```

(`~/.config/simplefin-go/…` on Linux, `%AppData%\simplefin-go\…` on Windows.)
Each folder holds every file that write changed, so a sync that touched an
included file restores as one unit. The newest 10 are kept.

```sh
simplefin-go backup list              # newest first, with the command that made each
simplefin-go backup restore           # undo the last write (asks first)
simplefin-go backup restore 20261208-153000
simplefin-go config set backups 30    # keep more; 0 turns backups off
```

A restore backs up the current files first, so it can be undone with another
`backup restore`. Files the write created are removed on restore.

## Profiles

Each profile has its own connection, journal and settings:

```sh
simplefin-go profile add business
simplefin-go --profile business sync
simplefin-go profile use business
```

## Environment

| Variable | Effect |
|---|---|
| `SIMPLEFIN_ACCESS_URL` | Use this access URL instead of the stored credential |
| `SIMPLEFIN_PROFILE` | Default profile |
| `SIMPLEFIN_GO_HOME` | Config/cache directory (default: OS config dir + `/simplefin-go`) |
| `SIMPLEFIN_NO_KEYRING` | Store credentials in a `0600` file instead of the keychain |
| `SIMPLEFIN_GO_NONINTERACTIVE` | Never prompt |
| `ACCESSIBLE` | Screen-reader-friendly prompts |

## Development

```sh
make test    # unit + end-to-end tests (validated with bean-check/hledger/ledger when installed)
make lint
make build
```

Releases are cut by pushing a `v*` tag. See [docs/RELEASING.md](docs/RELEASING.md).

## License

MIT. See [LICENSE](LICENSE).
