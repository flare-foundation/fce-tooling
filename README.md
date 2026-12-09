<div align="center">
  <a href="https://flare.network/" target="blank">
    <img src="https://content.flare.network/Flare-2.svg" width="300" alt="Flare Logo" />
  </a>
  <br />
  <a href="CONTRIBUTING.md">Contributing</a>
  ·
  <a href="SECURITY.md">Security</a>
  ·
  <a href="CHANGELOG.md">Changelog</a>
</div>

# FCC extension tooling

`fce`, the CLI for Flare Confidential Compute extensions built from the [extension scaffold](https://github.com/flare-foundation/fce-go-scaffold).

`fce` is a development tool: it builds, checks, deploys and tests extensions, signing with one keystore account, and isn't (yet) for operating an extension in production.
Some commands may come to serve production, as `fce renew` does for a machine's lease; others, such as `fce run`, never will.
In production, a Safe or a contract holds the extension's roles and makes their calls itself; the scaffold's [docs/owners.md](https://github.com/flare-foundation/fce-go-scaffold/blob/main/docs/owners.md) describes how.

> **Work in progress.**
> Restoring a wallet key from the data providers' backup, when no machine holds it any more, comes later.

## Install

In a clone of this repo:

```bash
go install ./cmd/fce
```

It puts `fce` in `GOBIN`, or `GOPATH/bin` when that is unset; keep that directory on your `PATH`.
`make install` runs the same command.
Built at a tag such as `v0.0.3` with no local changes, `fce` is that release; built anywhere else, it is a development build, which a fork's `fce-version` accepts with a warning.
Install `fce` only from Flare's official repository, or read the code of any other copy before you install it.
`fce` sends transactions signed with the keystore you give it, so a modified build can spend that account's funds.

## Commands

```text
fce conformance [-i-know-what-im-doing] [flags] dir...
fce conformance [-i-know-what-im-doing] [flags] [-fixtures dir] -- command [args...]
fce image dir...
fce repro dir...
fce image-check [-i-know-what-im-doing] dir...
fce encrypt -pubkey key [-tee address] < plaintext
fce deploy (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] dir
fce add-version (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] (-platform names | -test) [-i-know-what-im-doing] dir
fce governance (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] -signers addresses -threshold n dir
fce disable-version (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] (-hash codehash | -test) [-platform names] dir
fce status (-chain name | -rpc url) dir
fce run (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] [-indexer-db file] [-url url] [-port n] [-name name] [-detach] [-host-platform] [-i-know-what-im-doing] dir
fce stop (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] [-name name] dir
fce renew (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] teeId
fce send (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] [-value wei] [-timeout duration] dir (signature [args...] | calldata)
fce direct (-chain name | -rpc url) [-name name] [-timeout duration] dir opType opCommand [message]
fce wallet (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] [-tee address | -name name] [-proxy url] [-timeout duration] [-retry] dir
fce wallet create (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] dir
fce wallet add-key (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] [-wallet id] [-tee address | -name name] [-proxy url] [-timeout duration] [-retry] dir
fce wallet enable (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] [-wallet id] [-threshold n] dir
fce wallet restore (-chain name | -rpc url) (-account name | -keystore file) [-password-file file] -from tee -to tee [-wallet id] [-key n] [-timeout duration] dir
fce version
```

Each `dir` is an extension directory in a scaffold fork, such as `./template`.
The fork's `fce-version` file names the `fce` versions it works with: a version such as `v0.0.3`, or a prefix such as `v1.2` for every v1.2.x.
`fce` refuses a fork that names another, and a development build only warns.

- `fce conformance` builds the extension as its image does, or runs the command after `--`, starts it against a fake sign port, sends it each fixture as fcc-node would, runs the checks every extension must pass, and stops it with SIGTERM.
  The fixture format and the rules are in the scaffold's `docs/extension-contract.md`.
- `fce image` and `fce repro` run the fork's `make image` and `make repro` for the extension: the build recipe is the fork's, so anyone can rebuild a registered hash from the fork alone.
- `fce image-check` builds the image with `make image`, then checks it from the outside: its Dockerfile and attested config, hadolint, the binaries it runs, and a smoke run of the image as shipped.
  It needs Docker, and Go to build the probe it runs inside the image's containers.
- `fce encrypt` encrypts stdin to a TEE's public key, as fcc-node's sign port decrypts it (ECIES on secp256k1), and prints the ciphertext as hex.
  The key is `teeInfo.publicKey` from the TEE's proxy, `curl -s <proxy>/info | jq -c .teeInfo.publicKey`, or its x and y as 64 bytes of hex; with `-tee`, it refuses a key that isn't that TEE's.
  The plaintext comes from stdin, so it stays out of shell history.
- `fce deploy` deploys the extension's contracts with its `contracts/script/Deploy.s.sol`, registers them with FlareTeeManager, allows the deployer to own the extension's machines, and runs its `contracts/script/PostRegister.s.sol`.
  Run again, it finishes what is left, and changes nothing once all is done.
  It records the register transaction, signed, before sending it: a rerun waits for it, or sends the same one again, never a second, which would make a second extension.
- `fce add-version` builds the image with `make image` and allows its config digest, under the image's version label, on the platforms `-platform` names, such as `GCP_AMD_SEV`.
  The fork must have no uncommitted changes, so others can rebuild the image; that is a recommendation.
  `-test` allows fcc-node's fixed test code hash on `TEST_PLATFORM` instead, for a machine in test mode; that hash says nothing about the code.
  Its machines have no TEE and their operators hold their keys, yet contracts accept their signatures.
  Use it on an extension real users don't use, or disable it, `fce disable-version -test`, before they arrive.
  `fce add-version -test` and `fce status` warn about it.
- `fce governance` sets the signers that govern the extension's machines, and how many of them an action needs; a machine's `GOVERNANCE_*` settings must match them.
- `fce disable-version` disables a code hash, `-hash` or `-test`, on all its platforms or those `-platform` names, and pauses its machines in production there.
  It is for good: the registry can't enable a code hash again, nor allow it as a new version.
- `fce status` compares the extension's deployment record with the chain.
- `fce run` starts a test machine of the extension, takes it to production, and shows its logs; Ctrl-C pauses it on chain and removes it.
  With `-detach`, it returns once the machine is in production, and `fce stop` pauses and removes it.
  [Running a machine](#running-a-machine) describes both.
- `fce renew` extends the availability lease of a machine already in production.
  It asks that machine to attest a new challenge, asks one extension 0 machine to check it, and calls `confirmAvailability`.
  [Renewing a lease](#renewing-a-lease) describes it.
- `fce send` calls the extension's contract, at the address in its deployment record, with a function's signature and its arguments, such as `'myCommand(bytes)' 0x1234`, or with calldata, such as `cast calldata` prints for tuples and arrays.
  It finds the fee by simulating the call, raising the value until `ExtensionBase`'s `InsufficientFee` no longer reverts it; `-value` sets it instead.
  Then it waits for the result of each instruction the call sent, at each machine it went to, checks the TEE's and the proxy's signatures, and prints it; a call that sends none, such as submitting a result, ends once mined.
  Each step shows the time since the transaction was sent, and `fce direct`'s since the action was posted; it asks the proxy for results every 250 ms, and the RPC for the transaction's receipt every second.
- `fce direct` posts a direct action to the machine `fce run` started, or the one `-name` picks, the op type and command as names, such as `MY_EXTENSION MY_DIRECT_COMMAND`, and the message as hex; then it waits for the result as `fce send` does.
- `fce wallet` sets up wallets of EVM keys that machines of the extension generate and hold, fce run's or others in production, and copies keys between machines; [Wallets](#wallets) describes it.

## Deploying

`-chain` names a Flare network, `flare`, `songbird`, `coston` or `coston2`, and uses its public RPC; `-rpc` takes your own.
fce finds FlareTeeManager in Flare's contract registry.

The commands that send transactions sign with a key from a Foundry keystore.
Import it once with `cast wallet import <name> --interactive`, then pass `-account <name>`, or `-keystore <file>`.
fce asks for the password, or reads it from `-password-file`, and hands forge the same keystore; the key itself never goes in an argument or the environment.
The deployer owns the contracts and the extension.

fce keeps what it did in the extension's deployment record, `<dir>/deployments/<chain>.json`: the chain, FlareTeeManager, the contracts, the extension id, the versions it allowed, each with the commit its image was built from, the governance, and the wallet project with what `fce wallet` hasn't finished.
Commit it: it publishes the extension's addresses with its code, and the next commands read it.
A command that writes it, `deploy`, `add-version`, `governance`, `disable-version` or a wallet command, holds its lock until it ends, and fails at once if another fce holds it; the lock works on Unix only, macOS included.
On anvil the record is `anvil-<chain>.json`, which the scaffold's `.gitignore` leaves out.

`fce deploy` runs `forge soldeer install`, then the extension's scripts in `<dir>/contracts`, with these variables:

| Script | Reads | Writes |
|---|---|---|
| `Deploy.s.sol` | `FLARE_TEE_MANAGER` | JSON to `DEPLOY_OUTPUT`, a path under `deployments/`: `instructionSender`, and `stateVerifier` if the extension has one |
| `PostRegister.s.sol`, optional | `EXTENSION_ID`, `INSTRUCTION_SENDER`, and `STATE_VERIFIER` if there is one | nothing fce reads; it runs on every `fce deploy`, so running it again must change nothing |

## Running a machine

`fce run` is for testing and trying out an extension, not for running it in production.
Its machine runs fcc-node in test mode, so the extension needs a test version, `fce add-version -test`, and a governance, `fce governance`; and the account must be an allowed machine owner, as the deployer is.
It runs on the chain itself, not a fork: the chain's data providers deliver the machine's challenge and its instructions, and a fork has none.

It needs:

- Docker with Compose.
  The stack runs as `linux/amd64`, the TEE's platform and the only one fcc-proxy is built for; Docker emulates it on other hosts, such as Apple Silicon Macs, slowly but well enough for a test.
  `-host-platform` leaves the platform to Docker instead: the host's, or `DOCKER_DEFAULT_PLATFORM`'s.
- A source for the chain's signing policies and voters, which fcc-proxy reads.
  By default it reads them through the RPC fce uses, the network's public one or `-rpc`, which must be reachable from fcc-proxy's container, so not on loopback.
  fcc-proxy then takes the initial signing policy and the voters' keys from that RPC unverified, and they become the TEE's root of trust: fine for a test machine, not for production.
  `-indexer-db` reads them from a flare-system-c-chain-indexer database instead; fce runs no indexer, since a new one would take too long to catch up.
  It names a TOML file with the database's `host`, `port`, `database`, `username` and `password`; keep it private.
- A public URL, where the data providers and the availability check reach the machine.
  fce opens a cloudflared quick tunnel by default; `-url` takes your own, which must forward to fcc-proxy's external API, on the `127.0.0.1` port `-port` sets.
  trycloudflare refuses a quick tunnel now and then; fce tries again every 30 seconds, five times in all.

`fce run` checks the chain first, builds the image with `make image`, and starts fcc-node with it, fcc-proxy and Redis.
Only fcc-proxy's external API leaves the stack: on `127.0.0.1`, and through the tunnel if fce opened one.
fcc-proxy signs with a key fce makes for the run, and takes direct actions with an API key fce makes too.
The two keys, the RPC's URL and the indexer's password stay in the run's directory, `fce/run` under your user cache directory, readable only by you.

fce then registers the machine, which attests the chain's challenge; asks one of the system's machines to check that it is available; and puts it in production.
Registering and the availability check pay fees, and each step pays gas.
Each fcc-node start makes a new key, so each run registers a new machine.

A machine stays in production after it stops running, and sends keep being routed to it, so stopping pauses it on chain before removing the stack.
If pausing fails, fce keeps the run's directory, and `fce stop` tries again; `fce run` refuses to start until then.
It also refuses while another machine of the extension is in production, one fce doesn't run here; that is a recommendation.

`-name` runs another machine of the same extension beside the first, in its own stack and directory, such as to copy a wallet key to it before the first stops:

```
fce run -chain coston2 -account <name> -detach ./examples/capsule
fce run -chain coston2 -account <name> -detach -name b ./examples/capsule
fce stop -chain coston2 -account <name> -name b ./examples/capsule
```

`fce stop`, `fce direct` and `fce wallet` pick a machine with `-name`, `default` for the one run without; with one running, they take it.
`fce send` needs none: it waits at every machine its instruction went to.

fcc-proxy also forwards the machine path lists the governance signs, which allow copying wallet keys between the extension's machines; fce has it look for a new one every 30 seconds, instead of fcc-proxy's 10 minutes.

### By hand

`fce run` does all of this itself.
Set the stack up by hand only to run it another way, such as on another host or with fcc-proxy settings fce leaves at their defaults; it is the same setup as the files fce writes to the run's directory.

The extension needs what `fce run` needs: a test version, a governance, and an allowed machine owner.
Build its image with `make image` in your fork, which loads it as `fce/<dir>`, such as `fce/template`.

fcc-proxy follows three contracts, which Flare's contract registry names; with `RPC` set to the network's RPC:

```bash
for name in FlareSystemsManager Relay VoterRegistry; do
  cast call --rpc-url "$RPC" 0xaD67FE66660Fb8dFE9d6b1b4240d8650e30F6019 'getContractAddressByName(string)(address)' "$name"
done
```

In an empty directory, make fcc-proxy's key and the API key its `/direct` takes, readable only by you:

```bash
(umask 077 && printf 'PRIVATE_KEY=%s\nDIRECT_API_KEY=%s\n' "$(openssl rand -hex 32)" "$(openssl rand -hex 32)" > proxy.env)
```

The key's address, which `cast wallet address` derives, is the proxy id the machine registers with.

Then `proxy.toml`, with the chain's id, the three addresses, FlareTeeManager's and the governance's signers and threshold as on chain; keep it private too if the RPC's URL carries a key:

```toml
chain_id = 114
redis_port = "redis:6379"
machine_path_list_fetch_interval = "30s"

[chain]
source = "rpc"
url = "https://coston2-api.flare.network/ext/C/rpc"

[logging]
level = "INFO"
format = "console"

[addresses]
flare_systems_manager = "0x…"
relay = "0x…"
voter_registry = "0x…"
machine_path_manager = "0x…" # FlareTeeManager

[governance]
signers = ["0x…"]
threshold = 1

[ports]
internal = "6661"
external = "6662"

[direct]
enable = true
```

To read an indexer's database instead, set `source = "indexer"`, drop `url`, and add a `[db]` table with `host`, `port`, `database`, `username` and `password`.

Then `compose.yaml`, with the extension's id as 32 bytes in hex, the account that will register the machine, and the governance's signers and threshold exactly as on chain, since the machine attests their hash:

```yaml
services:
  redis:
    image: <RedisImage>
    command: [redis-server, --save, "", --appendonly, "no"]
  node:
    image: fce/template
    pull_policy: never
    environment:
      MODE: "1"
      CHAIN_ID: "114"
      PROXY_URL: http://proxy:6661
      INITIAL_OWNER: "0x…"
      EXTENSION_ID: "0x…"
      GOVERNANCE_SIGNERS: "0x…,0x…"
      GOVERNANCE_THRESHOLD: "1"
      LOG_LEVEL: INFO
  proxy:
    image: <ProxyImage>
    user: "<uid>:<gid>"
    env_file: [proxy.env]
    volumes:
      - ./proxy.toml:/app/config/config.toml:ro
    ports:
      - 127.0.0.1:6662:6662
    extra_hosts:
      - host.docker.internal:host-gateway
    depends_on: [redis, node]
  tunnel:
    image: <TunnelImage>
    command: [tunnel, --no-autoupdate, --url, http://proxy:6662]
    depends_on: [proxy]
```

- The images are the ones [`internal/stack/stack.go`](internal/stack/stack.go) pins by digest: `RedisImage`, `ProxyImage` and `TunnelImage`.
- `MODE: "1"` is fcc-node's test mode, so the machine attests fcc-node's test code hash on `TEST_PLATFORM`.
- `user` is yours, `id -u` and `id -g`, so fcc-proxy can read a private `proxy.toml`.
- Publish only port 6662, fcc-proxy's external API, and only on `127.0.0.1`; port 6661 serves fcc-node without authentication and stays inside the stack.
- `host.docker.internal` reaches an indexer's database on your host.
- Leave out `tunnel` when you bring your own public URL, forwarding to `127.0.0.1:6662`.

Start the stack, check the machine's TEE info, and read the tunnel's URL:

```bash
DOCKER_DEFAULT_PLATFORM=linux/amd64 docker compose up --detach
curl -s http://127.0.0.1:6662/info | jq '.teeInfo.lastSigningPolicyId, .machineData'
docker compose logs tunnel | grep -o 'https://[a-z0-9-]*\.trycloudflare\.com' | grep -v '//api\.'
```

`/info` answers once fcc-proxy has read the chain and fcc-node has started, within a few minutes.
`machineData` shows the extension's id, the owner, the governance's hash and the test code hash; `lastSigningPolicyId` must reach the chain's current reward epoch before the machine registers:

```bash
cast call --rpc-url "$RPC" <FlareSystemsManager> 'getCurrentRewardEpochId()(uint24)'
```

fce has no command that registers a machine it didn't start, so taking this one to production means calling FlareTeeManager yourself, as `fce run` does:

1. `register`, with the machine data and its signature from `/info`, the signature's last byte raised by 27, the proxy id, the public URL and the owner, paying the `F_REG` `TEE_ATTESTATION` fee that `calculateFeeByTeeIds` gives.
   It sets a challenge, which the data providers send the machine as an instruction; the receipt's `TeeInstructionsSent` event gives its id.
2. Wait until the machine's proxy serves that instruction's result, `GET /action/result/<instructionId>?submissionTag=threshold`, with status 1.
3. `requestAvailabilityCheckAttestation`, naming a machine of extension 0 in production to check this one, paying the `TeeAvailabilityCheck` fee and that machine's `F_FDC2` `PROVE` fee.
   Read the check's result from that machine's proxy.
4. `toProduction`, with the proof decoded from that result, before the challenge expires.
5. When done, `pause` the machine, then `docker compose down --volumes`; until it is paused, sends keep being routed to it.

`fce send` works with such a machine, since it finds machines on chain; `fce direct` and `fce stop` know only the machines `fce run` started.
Post direct actions to `http://127.0.0.1:6662/direct` instead, with the API key in an `X-Api-Key` header and the body the scaffold's template README shows.

## Wallets

`fce wallet` sets up wallets whose keys machines of the extension generate and hold, so the extension can sign or decrypt with a wallet key, as the scaffold's `wallets` example does.
Each key is an `EVM` key signing with `keccak256-secp256k1-ecdsa`; the account that signs is each wallet's only admin, with no cosigners.

```
fce wallet create -chain coston2 -account <name> ./examples/wallets
fce wallet add-key -chain coston2 -account <name> [-tee <address>] ./examples/wallets
fce wallet enable -chain coston2 -account <name> [-threshold n] ./examples/wallets
```

1. `create` lets the account own the extension's wallet projects and the extension use `EVM` keys, two calls only the extension's owner may make.
   It creates the extension's wallet project, once.
   Then it creates a wallet in it, sets the account as its admin, confirms it and closes its initialization.
   Run again, it resumes the wallet being set up; once that one is enabled, it creates another.
2. `add-key` has a machine generate a key, paying the `F_WALLET` `KEY_GENERATE` fee, waits for the machine's result, checks the TEE's signature over the key's proof, and confirms the key with it.
   The machine is the one `fce run -detach` started, or any machine of the extension in production that `-tee` names, run by hand or by another operator; fce reads its proxy's URL from the chain, and `-proxy` overrides it.
   Run it once per key, each on its own machine.
3. `enable` sets the multisig threshold, 1 unless `-threshold` says otherwise, and enables the wallet, which then takes no more keys.

`add-key` and `enable` work on the wallet `create` is setting up, or the one `-wallet` names.
`fce wallet` alone runs all three for one key, on fce run's machine or `-tee`'s, for the project's first wallet.
Each step is skipped when done, so run a command again after a failure: a rerun finishes what is left.
If `fce wallet` alone finds the wallet it was setting up enabled already, by an earlier run cut short or outside fce, it shows it, forgets it and stops.
With no wallet in progress, it stops if the project has an enabled wallet, so a rerun never pays for a second.
`fce wallet create` starts another.

A key the machine failed to generate, with a result the TEE signed, is forgotten, and a rerun asks for a new one, paying the fee again.
If the machine's proxy says the data providers declined the instruction instead, fce keeps the key, since that answer carries no TEE signature and a proxy can fake it; `-retry` gives it up and asks for a new one, paying the fee again.
A key whose machine is suspended or paused is kept for a later run, as the machine may return to production; one whose machine is banned is forgotten.

The chain keeps the wallets, their keys and the machines holding each key, and `fce status` shows them, each holder with its machine's status.
The deployment record keeps the wallet project and only what fce sent and hasn't finished: the wallet being set up and the keys asked for, so a rerun resumes them.
A transaction whose result is only in its receipt, such as the one creating a wallet or asking for a key, is recorded there, signed, before fce sends it: a rerun waits for it, or sends the same one again, never a second; fce checks the chain before sending any other.
fce waits for each transaction up to `-timeout`, 5 minutes for `create` and `enable`; run the command again to keep waiting.

A key lives only in the memory of the machines holding it, and an enabled wallet takes no more keys: once every holder is gone, the key is lost, and a contract that names the wallet for good needs a new deployment.
A wallet on fce run's machine lasts as long as that machine, unless its keys are copied to another first.

### Copying keys

`fce wallet restore` copies a wallet's keys from one machine of the extension in production to another, which then holds them too:

```
fce wallet restore -chain coston2 -account <name> -from default -to b ./examples/capsule
```

`-from` and `-to` each take a TEE's address or the `-name` of a machine fce runs, `default` for the one run without.
It copies every key of the wallet `-from` holds and `-to` doesn't, or the one `-key` names; the wallet is the project's only one, or the one `-wallet` names.

1. The machine path list: the extension's active list must allow `-from` → `-to`.
   If it doesn't, fce makes a new one of the active list's paths and that pair, finalizes it, and signs it.
   The list counts only signatures of signers of the governances its machines registered with.
   Before it sends anything, fce refuses unless the account is a signer of one of them, and names those it isn't a signer of.
   fce keeps the paths it adds in the deployment record, and finalizes and signs the list only while it holds exactly those, over a message hash fce computes itself and checks against the chain's.
   If someone else changed the list, or a newer list became active since fce took its paths, fce leaves it unsigned and forgets it: run `fce wallet restore` again to make a new one.
   If the list needs more signatures, with a threshold above 1 or a governance the account isn't a signer of, fce exits listing each governance's signatures and threshold: its other signers call `signMachinePathList`, then run `fce wallet restore` again.
   Then it waits until both machines' nodes have the list, which their proxies forward from the chain.
2. `directBackup`, paying the `KEY_DIRECT_BACKUP` fee: the source encrypts the key to the destination's TEE key and signs it; fce checks that signature.
3. `directRestore`, paying the `KEY_DIRECT_RESTORE` fee: the data providers fetch the backup from the source's proxy and hand it to the destination, which decrypts and keeps the key.
   The backup must be from the current or the previous reward epoch; an older one is made again.
4. `confirmKey` with the destination's signed proof, so instructions for the key reach it too.

Each step is kept in the deployment record until done, its transactions included, so a rerun resumes it and waits for a transaction still pending rather than sending it again; `fce status` shows the active list.
The record forgets a key's restore once its destination holds the key, or once either machine is banned; a machine suspended or paused may return to production, so its restore is kept.

A test machine, such as fce run's, has no TEE, and its operator can read its memory, the wallet key included: use a wallet with a key on one for tests only, never for funds or secrets of value.

## Renewing a lease

`fce renew` extends the availability lease of a machine already in production.
It does not register a machine, and it does not need the extension directory.
Any account can sign it.

```bash
fce renew -chain coston2 -account <name> <teeId>
```

It asks the machine to attest a new challenge, asks one extension 0 machine to check that attestation, and calls `confirmAvailability` with the proof.
The new end is the proof's time plus the chain's availability duration.
Time left on the current lease is not added.
The challenge lasts the chain's challenge duration, and `fce` asks for a new one if that window closes on the way.
Within that window the chain reuses the machine's challenge, so a rerun soon after an earlier request may pay for an availability check the challenge expires before.
On Coston2 the lease is 6 hours and the challenge window is 10 minutes.
On Songbird and Flare the lease is 3.5 days, and the challenge window is still 10 minutes.

A machine that is not in production needs `toProduction` instead.
`fce run` does that for a test machine it started.
`fce renew` refuses any other status.

## Production

`fce` doesn't run production machines, and isn't (yet) for operating a production extension.
`fce renew` extends the lease of a machine that is already in production.
The scaffold's [docs/production.md](https://github.com/flare-foundation/fce-go-scaffold/blob/main/docs/production.md) drafts running one, a work in progress; it builds on [By hand](#by-hand).

## Checks

Each check is either required or a recommendation.
A required check covers what the extension can't work or be registered without; it always fails.
A recommendation fails too, unless the developer turns on the i-know-what-im-doing mode, with the flag `-i-know-what-im-doing` or a file `fce-i-know-what-im-doing` in the extension's directory; then it only warns.
`fce` says when the mode is on, and prints the file's text as the reason.
`fce repro` has no recommendations: it fails when the two builds differ.

## Development

- `make lint`: golangci-lint (pinned in the Makefile), and `go.mod` must be tidy.
- `make test`: go test with cgo off, then on with the race detector.
- `make test-fork`: deploy, add-version, governance, disable-version, status, send, wallet up to its keys, and restore's and stop's refusals on an anvil fork of Coston2, and the launcher mirror.
- `make test-live`: deploy, run, send, direct, renew and stop the template on Coston2, with real funds.

[CONTRIBUTING.md](CONTRIBUTING.md#setting-the-environment) lists what they need; read it before opening a pull request.
