# Changelog

## [Unreleased]

### Added

- `fce renew` extends the availability lease of a machine already in production: a new attestation, an availability check, and `confirmAvailability`.

## [v0.0.3] - 2026-12-08

### Added

- `fce wallet`: wallets of EVM keys that machines of the extension generate and hold, fce run's or any in production `-tee` names: `create`, `add-key` once per key, and `enable`, or all three for one key; `fce status` shows the wallets, their keys and each key's holders.
  A rerun finishes what is left and never pays twice: fce records each paid transaction, signed, before sending it, stops once the project has an enabled wallet, asks anew for a key the TEE signed a failure for, and keeps one only the proxy says was declined until `-retry`; a wallet command locks the deployment record on Unix, and waits end at `-timeout`.
- `fce wallet restore`: copies a wallet's keys from one machine of the extension in production to another, with `directBackup` and `directRestore`, making and signing the machine path list that allows it if needed; `fce status` shows the active list.
  It signs only a list holding exactly the paths it added, over a message hash it computes and checks against the chain's, and refuses before sending anything unless the account signs for a governance a machine of the list registered with; while the list needs more signatures, it exits listing each governance's.
- `fce run -name` runs another machine of the same extension beside the first, which the check for other machines in production leaves out while its stack is up; `fce stop`, `fce direct` and `fce wallet` pick one with `-name`.
- `fce run` has fcc-proxy forward the machine path lists the governance signs, looking every 30 seconds.

### Changed

- `fce` checks and runs forks of scaffold v0.0.3, whose `fce-version` names `v0.0.3`: a fork's `fce-version` may name an exact version as well as a prefix, and one with a leading zero, which no release matches, is refused.
  A released `fce` v0.0.2 refused forks of scaffold v0.0.2, whose `v0.2` named no `fce` release.
- `fce run` opens the quick tunnel again when trycloudflare refuses it, up to four times, also when cloudflared exits just after logging the refusal.
- Waits for a machine's results poll on through connection errors and 5xx answers, such as a tunnel's 502.
- `fce` warns when it skips a machine of the extension whose `state.json` it can't read, instead of skipping it silently.
- `fce deploy`, `add-version`, `governance` and `disable-version` lock the deployment record too, on Unix, and `fce deploy` records the register transaction, signed, before sending it, so a rerun never registers a second extension.
  fce keeps a recorded transaction the chain can't be asked about or a node doesn't show, and says to run again, or to check it on an explorer.
  The record is synced to disk before each send.
- `fce` no longer prints a URL that go-ethereum's errors quote, such as the RPC's, which may carry an API key.
- `fce status` skips the version checks when it can't read the code hashes, instead of reporting every version not allowed on chain.
- `fce encrypt -pubkey` takes hex without `0x`, or with `0X`, too, and `fce wallet` prints public keys with it.
- `fce conformance` closes its own idle connections before the SIGTERM: a spare one held up the extension's shutdown, failing "exit code 0 after SIGTERM" now and then.

## [v0.0.2] - 2026-11-27

### Added

- `fce`, the CLI for extensions built from the extension scaffold: conformance, the image checks and reproducibility; encrypting secrets to a TEE; deploying and registering extensions; running test machines and sending them instructions and direct actions.

### Changed

- fcc-node v0.1.0 replaces tee-node v0.0.30, and fcc-proxy v0.1.0 replaces tee-proxy v0.0.27: `fce` speaks fcc-node's wire format, so it checks and runs forks of scaffold v0.0.2, whose `fce-version` names `v0.2`.
- `fce send` and `fce run` report an instruction the data providers declined instead of a bad signature.
