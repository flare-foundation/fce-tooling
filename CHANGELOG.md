# Changelog

## [Unreleased]

### Added

- `fce`, the CLI for extensions built from the extension scaffold: conformance, the image checks and reproducibility; encrypting secrets to a TEE; deploying and registering extensions; running test machines and sending them instructions and direct actions.
- `fce wallet`: wallets of EVM keys that machines of the extension generate and hold, fce run's or any in production `-tee` names: `create`, `add-key` once per key, and `enable`, or all three for one key; `fce status` shows the wallets, their keys and each key's holders.
- `fce wallet restore`: copies a wallet's keys from one machine of the extension in production to another, with `directBackup` and `directRestore`, making and signing the machine path list that allows it if needed; `fce status` shows the active list.
- `fce run -name` runs another machine of the same extension beside the first; `fce stop`, `fce direct` and `fce wallet` pick one with `-name`.
- `fce run` has fcc-proxy forward the machine path lists the governance signs, looking every 30 seconds.

### Changed

- fcc-node v0.1.0 replaces tee-node v0.0.30, and fcc-proxy v0.1.0 replaces tee-proxy v0.0.27: `fce` speaks fcc-node's wire format, so it checks and runs forks of scaffold v0.0.2, whose `fce-version` names `v0.2`.
- `fce send` and `fce run` report an instruction the data providers declined instead of a bad signature.
- `fce run` opens the quick tunnel again when trycloudflare refuses it, up to five times, also when cloudflared exits just after logging the refusal.
- `fce` warns about a machine of the extension whose `state.json` it can't read, instead of skipping it.
- `fce encrypt -pubkey` takes hex without `0x`, or with `0X`, too, and `fce wallet` prints public keys with it.
- `fce conformance` closes its own idle connections before the SIGTERM: a spare one held up the extension's shutdown, failing "exit code 0 after SIGTERM" now and then.
