# Operations and recovery

The gateway requires mutually trusted participants. The management listener requires loopback. A non-loopback downstream FIX listener requires a password for every enabled client; TLS is optional and the example remains loopback-only. Without TLS, FIX passwords and messages are exposed to the network path; use an encrypted VPN and restrict access. By default, logged-on clients see globally allowed upstream broadcasts; optional per-client filters narrow delivery by message type, not order ownership. Local engine acceptance is not venue acceptance, and no exactly-once guarantee is made.

For network access use an encrypted VPN restricted to trusted developers and a distinct strong FIX Logon password per client. If TLS is enabled, provision a server certificate clients verify. SenderCompID identifies the session. The gateway checks tag 554 against that client's password. It does not check a separate tag 553. No per-IP authentication rate limiting is implemented, and security review is incomplete. Generic engine errors, failed passwords and rejected downstream reset requests share a global log limit of one per second. The next emitted error includes the combined `suppressed_errors` count. Engine and password failure counters still count every occurrence. IP denials have a separate limit. Set retention and storage limits in the log collector. Configure both Docker port publication and the listener bind address for the intended network. Keep management private.

## Start and verify

```sh
go run ./cmd/fix-multiplexer -config config/example.yaml -check-config
go run ./cmd/fix-multiplexer -demo
go run ./cmd/fix-multiplexer -config config/example.yaml
```

The demo uses synthetic data and temporary stores. The daemon uses configured durable stores. Default MsgTypes toward upstream: D, F, G, H, V, x; downstream defaults are 8, 9, j, W, X, Y, y, as listed in the example. `fanout.deny_message_types` overrides both the downstream-to-upstream and upstream-to-downstream allowlists; administrative types cannot enter either application path. Unsupported or read-only downstream submissions receive a gateway BusinessMessageReject. Upstream types outside fanout policy are counted as drops. See the [example configuration](../config/example.yaml) for client-specific settings.

## Identifying a build

Run `fix-multiplexer --version` or `docker exec fix-multiplexer /app/fix-multiplexer --version`. This prints a one-line summary without opening a configuration file, touching a session store or starting a listener. It works even when configuration validation fails.

At `info` or `debug`, the daemon records two events immediately after configuration validation.

- `build_info` includes the version, full commit, working tree status, UTC build timestamp, Go version and target platform. The command line shortens the commit to 12 characters. A `-dirty` suffix means Go detected local changes when compiling, which can include untracked files. A null `dirty` value means the build recorded no working tree status.
- `startup_config` shows the effective reset and reconnect policies, validation mode, FIX version, dictionary filename, TLS flags, filtered endpoint information, message lists, client counts, file output count and logging settings. These describe the selected configuration. Check `session` and `/ready` separately for connection status.

In `startup_config`, `downstream.listen_port` is the configured port for incoming FIX clients. `upstream.port` is the counterparty's destination port. Both ports are numeric. The local bind IP in `downstream.listen_host` is masked unless `logging.show_downstream_host` is enabled. For Docker, run `docker port fix-multiplexer` on the host to check the published port. For example, with `-p 19879:9879`, the log shows `9879` and clients use host port `19879`.

At `debug`, `startup_limits` records queue and message limits. Each `client_policy` uses the same hashed session label as delivery logs. For `receive_message_types`, null inherits the global fanout list and an empty array blocks application broadcasts. The global deny list takes precedence. Source IP restrictions appear as a flag and count. Credential references, raw CompIDs and directory paths are omitted.

Published images built with this workflow embed the selected release, commit and UTC build time. Local Go builds use `dev` and Go's embedded revision when available. Archive builds and local Docker builds without metadata report an unknown revision. A missing build timestamp is `unknown`. No Git installation is required at runtime.

For a versioned native build from a Git checkout, set the release and UTC timestamp at link time. Go supplies the commit and working tree state. Replace the example version with the release you are building.

```sh
pkg=fix-multiplexer/internal/buildinfo
go build -ldflags "-X $pkg.version=v1.2.3 -X $pkg.builtAt=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -o fix-multiplexer ./cmd/fix-multiplexer
./fix-multiplexer --version
```

For a source archive with a known revision, add `-X $pkg.commit=$COMMIT` to the same linker flags. See [local Docker builds](DOCKER_SETUP.md#check-the-executable-version) for the equivalent build arguments.

## Tracing an order

For one controlled test, edit the existing `logging` section, preserve any existing `redact_tags`, and restart with the same session stores. Use `metadata` instead of `messages` if you only need transmission stages.

```yaml
logging:
  level: debug
  mode: messages
```

Look for `msg=fix_frame` in the gateway log. For a client order and a returning execution report, expect these observations.

| Side | Direction | Stage | What happened |
|---|---|---|---|
| downstream | inbound | `engine_received` | The client order reached the engine before validation. |
| upstream | outbound | `writer_handoff` | QuickFIX handed the reconstructed order to its writer. |
| upstream | outbound | `socket_written` | The gateway wrote the full order to the external counterparty TCP or TLS connection. |
| upstream | inbound | `engine_received` | A report reached the engine before validation. |
| downstream | outbound | `writer_handoff` | QuickFIX handed the report to an individual client's writer. |
| downstream | outbound | `socket_written` | The full report was written to that client's connection. |

Match a handoff and write by hashed `session`, `sequence` and `msg_type` within the same connection. Callbacks run concurrently, so log lines can arrive out of order. Each FIX session has its own sequence numbers. Compare business identifiers such as tag 11 across sessions where available. Replays can repeat an identifier or sequence. Inspect `application` events for local routing outcomes such as `forward_failed`, `policy_drop`, `queued_upstream` or `prepared`. **Only a peer response or peer-side evidence establishes remote receipt or processing.** A local write can succeed even if the connection subsequently fails. Reconcile uncertain orders before retrying.

Socket writes are traced at debug level. At every log level, `socket_write_failed` reports the affected side, session, safe error category and attempted and written byte counts for the write call. A single upstream write may cover part of a message or several messages. `socket_trace_incomplete` means upstream byte matching stopped until reconnect after a mismatch or diagnostic limit. Missing evidence alone does not establish a failed send.

At info or debug, `mode: messages` adds the `fix` field to the two engine stages. The display uses `|` between fields and escapes literal pipes, backslashes and non-printable bytes. It preserves field order and repeated tags. Length and checksum describe the original frame. The display cannot be replayed. Only recognized application types qualify. Inbound payloads require a logged-on session. Unparseable messages and administrative payloads are excluded. Binary or ambiguous displays are replaced by `[omitted]`.

When upgrading from v0.4.1 or earlier, **review tag 58 if you use `messages` mode**. Application Text (tag 58) is now visible at receipt and handoff. To keep it masked, add `"58"` to your existing `logging.redact_tags` list. For example, `["44", "58"]` hides both price and text. The default `metadata` mode still omits message bodies.

For a rejected execution report (`35=8`, `150=8`), check tag 58 for the reason when tag 103 is absent. Free text can quote sensitive details, even from otherwise masked fields. This includes counterparty text copied into a gateway business reject (`35=j`). Administrative frames remain excluded from message logging.

The display masks standard credentials, account fields, sender and target CompIDs, certain other text fields and every occurrence of configured `redact_tags`. Masking 34 or 35 also replaces the application sequence with 0 or type with `redacted` in metadata. **Order identifiers, instruments, prices, quantities and custom fields can remain visible for every client.** Add masks for your dialect before enabling capture. Protect the logs, bound collector retention and check line-size limits. Restore `mode: metadata` and `level: info` after testing. Logging does not change routing, file outputs or the session stores.

## Diagnosing a failed Logon

Check `docker logs --since 15m fix-multiplexer` on the gateway. Use `side` and the hashed `session` to separate the upstream and downstream connections. For a downstream failure, `client_number` is the one-based position in `downstream.clients`, counting disabled entries. Compare against the configuration loaded at startup.

| Log event | Interpretation and next step |
|---|---|
| `authentication_failed` | A downstream client failed the password check. Tag 554 must contain the secret value. An environment variable name in YAML tells the gateway where to look up that value. This says nothing about upstream credentials. |
| `logon_sequence_too_low` | Compare `expected` at the gateway with `received` from the peer. For example, if the gateway expected 2818 and the client sent 71, restore its store before retrying to preserve replay. Otherwise the next low client Logon may trigger the [automatic reset offer](CONFIGURATION.md#downstream-sequence-resets). |
| `downstream_reset_rejected` / `downstream_reset` | Check the policy and the fresh Logon request for a rejection. A reset event means the previous client history was cleared. Verify the client received the reply. |
| `upstream_connection_failed` | For `stage=transport`, check reachability, source IP restrictions and TLS. For `stage=logon`, the FIX handshake did not complete. Check session IDs, sequence state and credentials with the counterparty. A disconnect alone does not identify the cause. |
| `session` | Look for `side=upstream` with `logged_on=true` and check for a subsequent disconnect. Check `/ready` for current routing readiness. Docker health alone only checks liveness. |

Avoid sharing raw FIX logs. Logon frames can contain plaintext credentials. A rejected password does not reset the store. QuickFIX/Go can still consume sequence numbers while rejecting a Logon, so check current numbers again after correcting credentials.

For one troubleshooting run, set `level: debug` **inside the existing `logging` section** and restart with the same session store. Keep `mode: metadata`. Leave the routing filters alone. With the default 60-second retry interval, collect about three minutes from startup, including the attempt after the reset. If investigating a scheduled disconnect, start collection before the disconnect. Avoid restarting repeatedly because each restart rearms the one-shot request.

```sh
docker logs --since 5m fix-multiplexer 2>&1 | grep -E '"side":"upstream"|"msg":"gateway"'
```

The `upstream_admin` debug events record engine frames. Outbound means handed to the engine writer. Only the peer can confirm arrival. Inbound observations precede validation. Look at `phase` on inbound frames to distinguish ordinary `logon`, requested `reset` and established `session` traffic.

| Message | Fields to compare |
|---|---|
| Logon (`A`) | `sequence` (34), inbound `expected`, `reset_flag` (141, including absent or invalid) and optional `next_expected` (789). For an automatic request, check for outbound 1 with Y, then inbound `phase=reset` at 1 with Y or absent and a successful session event. A live reset Logon is declined unless [live upstream resets](CONFIGURATION.md#live-upstream-resets) are enabled. |
| Logout (`5`) or Reject (`3`) | `text_category` is a hint derived from tag 58. Unknown text becomes `other`. Listing `"58"` in `redact_tags` also suppresses this hint. A Reject can include `reject_code`, `ref_tag` and `ref_seq`. A Logout can include `session_status`. |
| SequenceReset (`4`) or ResendRequest (`2`) | Check `new_seq` and `gap_fill`, or `begin_seq` and `end_seq`. QuickFIX/Go handles these for the upstream session only. |

At `info`, look for `upstream automatic reset confirmed without tag 141` for an implicit reply at 1. For an eligible higher reply, look for `upstream reset reply has a gap`, then `upstream gap recovered and heartbeat verified`. The old replay history ends on confirmation. Check readiness and the next counters. An `upstream_recovered` event summarizes multiple outbound Logons and elapsed time since the first one. Connection failures before a Logon do not count.

Application events identify a FIX replay with `possible_duplicate=true` (43) and include `original_sending_time` when 122 parses. Redacting 43 hides both fields. Redacting 122 hides the timestamp. A replay flag tells the receiver to check for duplicates. It cannot tell you whether the receiver previously processed the order. Check socket writes and the counterparty's business responses separately.

An unconfirmed automatic reset includes a `reason`. `peer_logout`, `peer_reject` and `reset_flag_no` describe peer replies. Check 34 for `reset_sequence_not_one` and 789 for `reset_next_expected_mismatch`. For `no_inbound_frame`, check the transport logs. For `sync_invalid_gap_fill`, `sync_invalid_heartbeat`, `sync_timeout` or `application_before_sync`, compare the peer's resend range and response with the [required exchange](CONFIGURATION.md#upstream-sequence-resets). A missing response cannot distinguish a silent refusal from a network failure. Return to `info` after troubleshooting.

## Recovery and eight-hour history

The [upstream reset settings](CONFIGURATION.md#upstream-sequence-resets) default to normal recovery. A fresh unexpected restart at 1, an explicit peer reset signal during Logon, or two consecutive qualifying low Logon replies trigger one automatic reset request after one second. Look for `upstream automatic reset requested` and verify confirmation followed by a successful upstream Logon. Set `upstream.reset_on_logon: false` to disable the handshake.

If the gateway logs `upstream automatic reset unconfirmed`, **pause submissions and reconcile uncertain orders and fills**. The peer may have reset even if its acknowledgement never arrived. The gateway keeps the previous history unavailable for replay across restarts. Counter catch-up alone cannot identify the session.

1. Keep the same persistent volume and a single owner of the upstream session. Stop the service before backing up its complete state. Do not edit counters, delete the hold, or roll back to an older binary while a reset is pending. Older versions cannot enforce the hold. Upgrading cannot retroactively identify a reset that an older version missed.
2. Confirm both next numbers, the session boundary and the disposition of outstanding orders with the counterparty. Coordinate a fresh reset signal if recovery stalls. For a planned offline restart from 1, agree on both sides starting anew, archive the old upstream directory securely and configure a separate empty upstream directory. Keep downstream stores intact. Only do this when previous replay can be abandoned.
3. Verify completion and readiness before resuming. An upstream outage affects readiness. Leave the container liveness probe independent of the counterparty.

For deployment planning, check the venue's session rules. For example, [Coinbase Exchange](https://docs.cdp.coinbase.com/exchange/fix-api/connectivity) describes different resend capabilities by endpoint. Monitor the duration of lost readiness and the recovery result. If repeated transport errors swamp the log collector, rate-limit identical warnings there while retaining the first error, reset decisions and recovery events. [NATS Server](https://docs.nats.io/reference/config/reconnect_error_reports) provides a useful Go example of limiting repeated reconnect reports.

For a peer-initiated reset during an established session, look for `phase=session` and `reset_flag=Y` in debug logs. With `allow_live_reset` enabled, expect `upstream live reset staged` followed by a local acknowledgement and restored readiness. While paused, submissions receive an upstream-unavailable error. An acknowledgement that fails to reach the engine writer within five seconds triggers a socket close. If the gateway declines the request, QuickFIX/Go starts Logout. A subsequent Logon uses the configured reconnect policy. Confirm both counters and reconcile any orders in flight with the peer after an interruption or store error.

For an optional file subscriber, see [file outputs](FILE_OUTPUTS.md). Monitor `fix_mux_file_output_healthy` and `fix_mux_file_output_dropped_total`; a `file_output_failed` event identifies a capture failure without logging its payload. Such failures make `/ready` false while existing FIX routing continues. A clean shutdown drains accepted capture work; a forced exit may leave queued data unwritten or a partial final record. Output-directory leases and retention are separate from FIX session stores. Preserve both kinds of data during recovery and remove a stale `.file-output.lock` only after confirming the previous process is gone.

Each FIX session owns its sequences and outbound history. Valid inbound PossDup application messages are forwarded, with new session framing. Outbound replay callbacks never create new routing. Clients must handle duplicate business messages.

`retention.downstream_replay_window` defaults to 8h. If a downstream resend asks for an application message older than that window, the gateway fails recovery and persists a retired marker. It does not silently gap-fill away expired business history or delete an open store. A retired session requires an explicit coordinated reset, or a new allowlisted SessionID. Offline-period fanout is never accumulated.

`retention.upstream_replay_window` defaults to 0s (no age cutoff), independently of downstream policy. Both sides remain subject to disk limits. This does not recover upstream traffic the venue never supplied.

Age limits govern replay eligibility, not rolling deletion from active stores. Engine files can retain older bytes until offline cleanup, while `session_limit_bytes` and aggregate `disk_limit_bytes` bound growth. Store writes include an overhead reservation. A durability/budget failure is latched and stops further application forwarding until the issue is resolved and the daemon restarted. No required history is silently erased. The CLI enforces overall startup/shutdown deadlines. If filesystem I/O prevents graceful shutdown, it exits with an explicit operational error and leaves leases for operator recovery.

Live disk accounting conservatively reserves body/index/sequence overhead before engine writes, plus metadata headroom. Reservations are not returned for overwrites or failed writes. Actual files are reconciled at most once per second of write activity; explicit maintenance inventory also scans disk. Reconciliation never reduces live reservations. The store-byte metric therefore includes headroom and can exceed actual disk usage, and a busy session can hit its budget early. Restart inventories preserved files without deleting history. Do not edit store directories while the daemon owns them.

## Offline client maintenance

Stop the gateway first. Maintenance acquires the same exclusive leases as the daemon, and refuses concurrent operation. Default maintenance is a dry run.

```sh
go run ./cmd/fix-multiplexer -list-clients
go run ./cmd/fix-multiplexer -prune-stale
go run ./cmd/fix-multiplexer -prune-stale -dry-run=false
go run ./cmd/fix-multiplexer -reset-client DEV_A
# Only after the client agrees to reset to sequence 1:
go run ./cmd/fix-multiplexer -reset-client DEV_A -dry-run=false
```

Prune eligibility requires an inactive client whose last disconnect is at least `inactive_client_ttl` ago. Active/unknown sessions are untouched. Retirement is persisted outside the removed per-session directory; restart cannot resurrect a pruned session. Disabled clients are not provisioned by the engine. Only configured downstream clients are selected; upstream state is never pruned by this command.

Store directories are hash-named beneath the configured roots. Metadata contains connection/retirement state, not FIX payloads. File-store bodies contain business messages for FIX resend and should be protected as sensitive data. Root ownership is restricted when creating new directories; do not reuse an insecure shared directory.

New outgoing FIX Logon records retain only session header and sequence metadata; the original Logon and its credentials are still sent to the peer. Stores and backups created by older versions may still contain Logon credentials in plaintext. Do not delete or reset those stores without coordinating session state. Restrict access to all stores and backups and use encrypted storage as appropriate: application messages and other session data remain sensitive. Metadata-only logging does not sanitize durable FIX stores. See SECURITY_REVIEW.md.

Checkpoints before the Phase 4 store-path regression fix could create engine files directly in a root. Such legacy files now block startup explicitly. Do not reset or delete them to get past the check: preserve their sequence state and migrate them offline into the correct session hash directory, or deliberately coordinate fresh session provisioning. There is no automatic legacy migration. Configuration-relative paths are resolved from the process working directory; run documented commands from the repository root.

## Hard crash recovery

A crash leaves `.gateway-lock` in each configured store root. This intentionally blocks accidental concurrent ownership. Verify the previous process has terminated, then remove only those two empty lock directories before restart. Do not remove message or sequence files. A hard-kill integration test executes this operator recovery step and verifies increasing persisted sequences after restart.

The lock is conservative: there is no automatic PID-based stale-lock deletion. If connection metadata was left active by a crash, stale pruning skips it; inspect the state and use explicit coordinated reprovisioning when needed. Fsync reduces durability uncertainty but cannot provide atomic end-to-end delivery.

## Current protocol limitations

FIX 4.4 only; identical XML dictionaries on both boundaries. Standard and customized dictionary-defined groups are rebuilt through engine APIs. Scalar extension tags survive. Body-level ordering follows the engine; custom ordering requirements need explicit compatibility tests. Original header/trailer fields other than MsgType are discarded, including routing delegation and replay indicators. Embedded SOH in EncodedText is unsupported by engine v0.9.12 and tested as a reconstruction error. No custom parser or engine fork is used.

## Health, transport bounds and logging

`/live` checks process serving; `/ready` requires the upstream logged on, routing active and required store health. Disconnected downstream clients do not make the entire service unready. `/metrics` reports routing outcomes, queue bytes/depth, engine queue credit, cached store usage, disk warning threshold, replay observations and hashed per-session labels. Disable HTTP with `service.health_bind: ""`. The CLI `-probe` flag performs a bounded local HTTP check.

`fix_mux_auth_failures_total` counts missing or invalid passwords for configured downstream sessions. It does not count unknown sessions or TLS handshake failures. The rate-limited `authentication_failed` event contains a hashed session label and a generic reason, never the password. These observations do not limit login attempts.

`fix_mux_ip_denials_total` counts connections denied by a configured client's `allowed_ips`. Check `connection_ip_denied` warnings for `source_ip` and the hashed claimed-session label when an allowed client cannot connect. Confirm the configured IP/range matches the client's observed public egress address, including any NAT or Docker/proxy address changes, then restart after editing configuration. The gateway closes an IP-denied socket before binding the FIX session; it sends no FIX Logout for that attempt. IP diagnostics have an independent global one-per-second log limit; `suppressed_denials` on the next event counts omitted events, while the metric counts every denial. Unknown sessions and pre-session TLS failures are excluded. The logged IP is intentionally unredacted; restrict log access and configure retention. Metrics have no source-IP labels.

Both network boundaries cap unread bytes before engine parsing. That cap also bounds read-ahead bursts; excessive bursts may cause disconnect even when individual messages are smaller than the limit. Downstream transport connections are capped at twice the number of enabled clients, with a minimum of two slots and a five-second initial read deadline. Established read inactivity has a 65-second bound and writes a five-second deadline, alongside FIX heartbeat handling.

`upstream.reconnect_interval` controls the interval between ordinary attempts to reconnect to the counterparty, default `60s`, minimum `1s`. A provisional automatic reset uses a one-second retry delay. Each downstream FIX client controls its own reconnect interval; the gateway cannot schedule clients' outbound attempts. Concurrent connection caps do not limit attempt rate, so use network controls and monitor authentication failures.

The allowlist supports at most 128 configured clients, including disabled entries. Older configuration files containing `service.max_clients` must remove that field; strict validation rejects it. The connection cap is calculated automatically.

The upstream engine connects through a private loopback transport bridge because its API has no custom dial/read hook. The engine and bridge authenticate each other using an ephemeral in-memory TLS identity; the bridge then performs separately configured, certificate-verified TLS against the venue when enabled. The bridge copies opaque bytes for that same FIX session. It does not interpret FIX, tunnel admin messages between independent sessions, or replace the engine. Independent logon/admin/sequence behavior remains at the two FIX boundaries.

An unauthenticated local peer can still consume the bounded bridge handshake slot temporarily. Run the gateway with trusted local processes and protect its process memory and stores. See SECURITY_REVIEW.md.

Downstream mTLS checks that the client certificate chains to the configured CA; it does not bind a certificate identity to one SenderCompID. Configure distinct per-client FIX passwords and use network isolation where individual client identities must be protected. A receive filter restricts message types, not visibility of other clients' orders within an allowed type.

Application sends admitted to the engine's internal queues are capped at 2MiB per session and 64MiB globally, in addition to routing queues and the routing 64MiB budget. Queue credit releases when the engine hands bytes to its writer, not when a peer accepts an order. Resends use the engine's synchronous writer path and are not refused for queue credit (that would risk gap-filling away business history). After a failed/disconnected send, conservative outstanding credit can remain until emission or daemon restart. Treat a full queue as a visible forwarding error, never as acceptance.

Default logs emit JSON timestamps, hashed session identity, direction, MsgType, sequence and outcome. They omit body values and untrusted engine error interpolation. Store payloads and [optional message logs](#tracing-an-order) are sensitive. The built-in lint gate uses go vet with the pinned CI Go version and gofmt.

See [test status](TEST_STATUS.md) and [implementation status](IMPLEMENTATION_STATUS.md) for verified scenarios and remaining acceptance gaps.
