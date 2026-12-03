# Changelog

## [Unreleased]

### Added

- `fce`, the CLI for extensions built from the extension scaffold: conformance, the image checks and reproducibility; encrypting secrets to a TEE; deploying and registering extensions; running test machines and sending them instructions and direct actions.
- `fce wallet`: wallets of EVM keys that machines of the extension generate and hold, fce run's or any in production `-tee` names: `create`, `add-key` once per key, and `enable`, or all three for one key; `fce status` shows the wallets, their keys and each key's holders.

### Changed

- fcc-node v0.1.0 replaces tee-node v0.0.30, and fcc-proxy v0.1.0 replaces tee-proxy v0.0.27: `fce` speaks fcc-node's wire format, so it checks and runs forks of scaffold v0.0.2, whose `fce-version` names `v0.2`.
- `fce send` and `fce run` report an instruction the data providers declined instead of a bad signature.
