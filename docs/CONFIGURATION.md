# FIX configuration and network setup

## Per-client read-only FIX subscribers

Set `read_only: true` on a downstream client to reject all its application submissions with a gateway BusinessMessageReject while preserving its FIX session. Omission defaults to writable. Writable clients still obey the global `upstream.app_message_types`; `[]` blocks all clients from submitting. `fanout.deny_message_types` takes precedence over both directional allowlists.

Omit `receive_message_types` to inherit the global fanout list; set it to `[]` for no upstream application messages, or specify an exact case-sensitive subset. Generated submission errors and upstream session Reject notices bypass receive filters. Subscriptions select message types, not order owners. Changing a client to read-only does not erase previously accepted messages from upstream resend history.

The annotated [example configuration](../config/example.yaml) shows writable clients and a read-only subscriber. This best-effort Drop Copy-style fanout receives only what the upstream sends and is not an authoritative audit trail.

## Configuration reference

Unknown YAML fields are rejected. Durations use Go notation such as `60s` or `8h`; bytes are integer counts. Required values have no usable default. Paths are relative to the process working directory. The example makes some explicit choices that differ from defaults, notably a 7-day inactive TTL.

| Key | Default and purpose |
|---|---|
| `service.name` | `fix-multiplexer`; service identifier. |
| `service.application_validation` | `proxy` (default) or `strict`. One [validation policy](#application-validation) applies in both directions. |
| `service.mode` | `nonproduction`; the only accepted value, retained for configuration compatibility. This field does not select a different delivery or security policy. |
| `service.bind` | `127.0.0.1`; validated loopback service address. |
| `service.health_bind` | `127.0.0.1:8081`; empty disables management HTTP. |
| `service.max_message_bytes` | `1048576`; maximum message size. |
| `service.upstream_queue_messages` | `1000`; upstream queue message limit. |
| `service.downstream_queue_messages_per_client` | `1000`; per-client queue message limit. |
| `service.startup_timeout`, `service.shutdown_timeout` | `15s`, `10s`; lifecycle deadlines. |
| `upstream.fix_version`, `downstream.fix_version` | `FIX.4.4`; both must match the only supported version. |
| `upstream.host`, `upstream.port` | Required counterparty host and port. |
| `upstream.sender_comp_id`, `upstream.target_comp_id` | Required gateway and counterparty identities. |
| `upstream.store_dir`, `downstream.store_dir` | Required distinct durable store directories. |
| `upstream.reconnect_interval` | Ordinary retries default to `60s`, minimum `1s`. A provisional automatic reset retries once after `1s`. |
| `upstream.allow_live_reset` | `false`. Accept a negotiated [peer-initiated live reset](#live-upstream-resets) on an established connection. Independent of `reset_on_logon`. |
| `upstream.reset_on_logon` | Defaults to `auto`, or `false` if logout or disconnect resets are enabled. Also accepts `true`. See [upstream sequence resets](#upstream-sequence-resets). |
| `upstream.reset_on_logout` | `false` by default. Enable to reset when the engine processes a FIX Logout. |
| `upstream.reset_on_disconnect` | `false` by default. Enable to reset even on unexpected disconnects and failed handshakes. |
| `upstream.app_message_types` | Defaults to `D`, `F`, `G`, `H`, `V`, `x`, `AB`, `AC`. An explicit list replaces these defaults. Use `[]` to block submissions. |
| `upstream.username`, `upstream.password` | Unset; optional secret references using exactly one of `env` or `file`. |
| `upstream.dictionary`, `downstream.dictionary` | Both default to `spec/FIX44.xml`. Paths must match. See [order extensions](#orders-and-multileg-options) for the optional dictionary. |
| `upstream.tls_enabled`, `downstream.tls_enabled` | `false`; opt in separately for each boundary. |
| `upstream.tls.*`, `downstream.tls.*` | `ca_file`, `cert_file`, `key_file`, `server_name` unset; `require_client_cert` false. Downstream TLS needs a certificate and key; downstream client-certificate verification needs a CA. |
| `downstream.listen`, `downstream.target_comp_id` | Required literal IP:port and gateway identity for downstream sessions. |
| `downstream.reset_on_logon` | Defaults to `auto` for all clients, including a gateway reset offer after repeated low Logons. Set `false` to disable online resets or `true` to require client requests. See [downstream sequence resets](#downstream-sequence-resets). |
| `downstream.clients` | Required list of 1–128 distinct client entries. |
| `downstream.clients[].sender_comp_id` | Required client FIX identity. |
| `downstream.clients[].disabled`, `read_only` | Both false; disable the client or prohibit its submissions. |
| `downstream.clients[].password` | Unset secret reference; required for enabled clients on non-loopback listeners. |
| `downstream.clients[].allowed_ips` | Omitted: no source IP restriction. `[]`: deny all sources. Otherwise up to 128 distinct IPv4/IPv6 addresses or CIDR ranges. |
| `downstream.clients[].receive_message_types` | Omitted inherits global fanout; `[]` receives no upstream application messages. |
| `downstream.duplicate_connection_policy` | `reject-new`; only supported policy. |
| `fanout.mode` | `live-only`; only supported mode. |
| `fanout.app_message_types` | `8`, `9`, `j`, `W`, `X`, `Y`, `y`; global downstream allowlist. |
| `fanout.deny_message_types` | Empty; denies matching application types in both directions. |
| `retention.downstream_replay_window` | `8h`; eligible downstream replay history. |
| `retention.upstream_replay_window` | `0s`; no upstream age cutoff. |
| `retention.inactive_client_ttl` | `8h`; minimum inactivity for explicit offline cleanup. |
| `retention.prune_active_sessions` | `false`; must remain false. |
| `retention.disk_warn_bytes`, `disk_limit_bytes` | `1073741824`, `2147483648`; storage warning and combined limit. |
| `retention.session_limit_bytes` | `67108864`; per-session limit. |
| `logging.mode` | Defaults to `metadata`. Use `messages` to include [masked application messages](OPERATIONS.md#tracing-an-order) in the gateway log at info or debug. Administrative messages remain metadata-only. |
| `logging.show_upstream_host` | Defaults to `false`. The [startup summary](OPERATIONS.md#identifying-a-build) shows a stable hashed host label and the port. Set to `true` to display the configured hostname or IP in trusted logs. |
| `logging.show_downstream_host` | Defaults to `false`. The startup summary includes the configured FIX listener port and a hashed bind address. Set to `true` to show the local bind IP in trusted logs. This setting is independent of `show_upstream_host`. |
| `logging.level` | Defaults to `info`. Use `debug` for [upstream administrative diagnostics](OPERATIONS.md#diagnosing-a-failed-logon) and application delivery stages including external socket writes on both sides. `warn` and `error` suppress frame events. Restart to apply changes. |
| `logging.redact_tags` | Empty by default. Masks the listed tags in application logs on both sides and omits matching upstream admin diagnostics. In `messages` mode, add `"58"` to hide application Text, including rejection reasons. Credential fields stay masked. Forwarding and replay are unaffected. |
| `outputs` | Omitted: no file capture. Optional file subscribers with their own receive filters, bounded queues, size/day rotation and file-count retention. See [file output configuration](FILE_OUTPUTS.md). |

## Application validation

**Upgrade impact.** Existing configurations that omit this key now use `proxy`. Orders and reports that previously failed local business-field validation can reach the other peer. Choose `strict` before upgrading if clients rely on the previous local rejections.

```yaml
service:
  application_validation: proxy
```

| Mode | Behavior |
|---|---|
| `proxy` | Leave nonempty scalar business values to the peer, including unfamiliar enums and formats. Allow extra top-level scalar tags and omitted business fields. A peer can reject an order that the gateway forwards. |
| `strict` | Apply the configured dictionary's business-field membership, required fields, types and enumerations. Retain the previous allowance for user-defined tags (5000 and above). |

Both modes keep session and Logon checks, authentication, message-type policies, size limits and repeating group checks. Message types and group layouts must be in the shared dictionary. Duplicate scalar tags, empty fields, missing required groups and incorrect group counts can still cause a session Reject. Keep custom group members in the dictionary. A tag unknown to the group can mark its end and be interpreted as a top-level field. The gateway cannot infer a private group layout or translate between dialects.

## Orders and multileg options

The standard FIX 4.4 dictionary supports `AB` (New Order Multileg) and `AC` (Multileg Order Cancel/Replace). A single-leg option can use `D`. Use `F` for an Order Cancel Request.

**Upgrade impact.** Omitting `upstream.app_message_types` now permits `AB` and `AC` for writable clients. To preserve the old policy, explicitly list `["D", "F", "G", "H", "V", "x"]`. If you already have a list, append only the types you need. Retain existing restrictions and review `fanout.deny_message_types`, which overrides both directions.

For the extra scalar fields below, **proxy mode works with the standard dictionary**. Leave both dictionary keys unset unless you need custom message or group definitions.

To retain strict validation with the selected extensions, merge the following into your existing sections. Both dictionaries ship in the image under `/app/spec`. Relative paths work from the repository root or the image's default working directory. A volume mounted over `/app/spec` hides the bundled files.

```yaml
service:
  application_validation: strict
upstream:
  dictionary: spec/FIX44-orders.xml
  app_message_types: ["D", "F", "G", "H", "V", "x", "AB", "AC"]
downstream:
  dictionary: spec/FIX44-orders.xml
```

The [extended dictionary](../spec/FIX44-orders.xml) adds optional top-level fields to specific messages.

| Message | Additional fields |
|---|---|
| New order and replacement (`D`, `G`) | Rule80A (47), TradingSessionID (336), PutOrCall (201), MaturityDay (205) |
| Multileg order and replacement (`AB`, `AC`) | Rule80A (47), TradingSessionID (336) |
| Cancel (`F`) | HandlInst (21), PutOrCall (201), MaturityDay (205) |
| Execution report (`8`) | Rule80A (47), LegRefID (654), PutOrCall (201), MaturityDay (205) |

The extended dictionary also accepts nonempty SymbolSfx (65) strings beyond `CD` and `WI` wherever the field is allowed. In strict mode both dictionaries retain required fields, other enum checks and repeating group validation. Confirm the peer accepts the fields you send.

In NoLegs (555), begin each leg with LegSymbol (600). When both appear, LegCFICode (608) must precede LegSecurityType (609). Reversing them can produce a session Reject (`35=3`) with `371=555` and `373=16` even if the count is correct. Check field order as well as leg count. A gateway BusinessMessageReject (`35=j`) reporting an unsupported application message type points to routing policy.

Validate the YAML with `-check-config`, then restart with the same session storage. Startup loads the dictionaries. Test orders, cancels and returning reports with a mock or test counterparty before using the configuration for live flow.

## Upstream sequence resets

The upstream initiator tries normal recovery first by default. A confirmed reset starts both directions at 1 and ends FIX replay for the previous session. Reconcile outstanding orders and missing execution reports separately. Downstream sessions retain their independent sequence numbers.

**Upgrade impact.** In `auto`, an upstream peer can now confirm the gateway's reset request with a fresh sequence-1 Logon that omits tag 141. This ends the previous replay history. To preserve replay, set `upstream.reset_on_logon: false` and leave all other reset switches off. Defaults are shown below.

```yaml
  reset_on_logon: auto
  allow_live_reset: false
  reset_on_logout: false
  reset_on_disconnect: false
```

- `false` keeps normal recovery during connection setup. The gateway declines unsolicited reset requests during that handshake.
- `true` tells QuickFIX/Go to reset before **every** upstream Logon attempt, including failed attempts. The old local history is lost before the peer can confirm. Use only by prior agreement.
- `auto` starts with normal sequence recovery. A fresh peer reset signal (`141=Y`, `34=1`), an unexpectedly low Logon at 1, or two consecutive qualifying low Logons trigger one provisional request. A normal Logon at 1 when the gateway already expects 1 needs no recovery.

Only fresh Logons from the configured peer without replay indicators qualify. Ordinary replies can omit 141 or carry `141=N`. If the gateway expects 4176 and receives 1, it requests a reset on the second connection. For other low numbers, such as 2775 and 2778, two successive replies with positive numbers below the same expected number and increasing sending times are required. A missing or invalid reply breaks that pair.

A pending reset request uses a one-second reconnect delay. All other attempts use `upstream.reconnect_interval`. QuickFIX/Go keeps a fixed one-second retry timer in automatic mode. The private bridge waits out any remaining ordinary delay before the internal TLS handshake so the engine cannot start a Logon during that wait.

Before requesting a reset, the gateway saves a hold on the previous upstream history and stages its Logon (`141=Y`, `34=1`) in memory. Only a fresh, valid reply from the configured peer during this request is eligible. An explicit `141=N` refuses the reset. If the peer supplies [NextExpectedMsgSeqNum (789)](https://www.fixtrading.org/wp-content/uploads/download-manager-files/FIX_Session_Layer_June_2020.pdf#page=23), it must be 2.

- **Reply at 1** with `141=Y` or no 141. After QuickFIX/Go accepts the Logon, both sides continue at 2.
- **Reply above 1 without 141**. Some peers have already advanced since restarting. The reply must have a later sending time and a sequence above the triggering low Logon but below the old expected number. Routing stays offline. QuickFIX/Go requests the gap from 1. The gateway requires in-order GapFill messages (`35=4`, `123=Y`) through the reply and a fresh in-order Heartbeat echoing its new TestRequest ID within the ten-second trial. A peer ResendRequest can access only provisional admin traffic. Missing business messages need reconciliation. The gateway aborts on application traffic during this trial, an invalid response, a hard reset or timeout.

The second path is a compatibility policy. A matching Heartbeat shows that the peer processed a new challenge. It cannot establish what happened to earlier orders. Use `false` before first use if you require explicit coordination for every reset.

Success replaces previous replay history and clears retry state. On refusal or interruption before confirmation, the gateway preserves the old store and resumes ordinary reconnect timing **with prior replay and routing blocked**. A matching counter alone cannot lift the hold. Another attempt in the same process requires a fresh low Logon above 1 followed by a newer restart at 1 at least a minute after the last request. A process restart clears the in-memory evidence and retry count. The hold survives in the session directory. Changing the policy while a hold exists prevents startup. See [recovery steps](OPERATIONS.md#recovery-and-eight-hour-history).

An outage, retry count, gap size, missing replay, authentication error, Reject, or Logout text cannot trigger `auto`. A peer that only sends “sequence too low” or closes the connection requires operator coordination. Confirm that the peer supports this exchange and protect the connection against impersonation. Loss of confirmation can leave the two sides with different histories. A crash during the confirmed file-store reset can also require manual recovery.

If either logout or disconnect reset is enabled, an omitted `reset_on_logon` defaults to `false` for compatibility. Explicit `auto` conflicts with either switch enabled and fails validation. With any unconditional reset enabled, QuickFIX/Go sends `141=Y` when both counters are at 1, including on a fresh store. The peer must confirm the request with `141=Y` and `34=1`.

### Live upstream resets

Keep `upstream.allow_live_reset` off unless both sides agree on the reset time and that the counterparty initiates it. See [FIX Session Layer §4.4.2](https://www.fixtrading.org/wp-content/uploads/download-manager-files/FIX_Session_Layer_June_2020.pdf#page=25). Secure the connection with verified TLS or a trusted private tunnel. The gateway relies on the established session and configured peer identity. A CompID alone cannot authenticate a network peer.

With this switch on, a fresh upstream Logon (`35=A`, `34=1`, `141=Y`) can restart both sequence streams on the same connection. The switch acts independently of `reset_on_logon`, including when that option is false. The gateway never initiates a scheduled live reset. A bare sequence 1 during normal traffic cannot trigger it. QuickFIX/Go continues to handle SequenceReset (`35=4`) separately.

1. The peer's sending time must be within 120 seconds of the gateway clock and newer than the establishment Logon and prior accepted live reset. The gateway checks session identity and rejects replay indicators.
2. The gateway pauses upstream routing and rejects new submissions with a gateway error. It invalidates queued work from the previous session generation and waits for a send already in progress. It declines the reset if an upstream application frame still awaits the engine writer, Logout has begun or the gateway has requested a resend on this connection. QuickFIX/Go does not expose when its buffer of out-of-order messages has drained, so the resend safeguard lasts until reconnect.
3. QuickFIX/Go queues a credential-free Logon acknowledgement at 1 with `141=Y`. The gateway stages it in memory. Once the engine hands that acknowledgement to its writer, the gateway replaces upstream replay history and resumes routing with both next numbers at 2. Downstream sessions keep their counters and stores.

A disconnect before writer handoff discards the staged reset. Separate unconditional lifecycle reset options still apply. A write failure or crash during commit can require manual recovery. Writer handoff cannot prove delivery to the peer. Coordinate a quiet window with no outstanding traffic and reconcile uncertain orders and fills if interrupted. See [operations](OPERATIONS.md#diagnosing-a-failed-logon).

## Downstream sequence resets

Existing gateway configurations default to `downstream.reset_on_logon: auto`. This applies separately to every enabled client, including read-only subscribers. The client always opens the connection and sends the first Logon. The gateway never forwards a reset to other clients or upstream. **Before upgrading**, set this option to `false` if a client must retain its previous replay history or cannot safely handle an unsolicited reset.

| Value | What the gateway accepts on a new connection |
|---|---|
| `auto` | Ordinary FIX recovery, a client reset request, or one gateway offer after two consecutive low Logons without tag 141. |
| `false` | Ordinary Logon only. Use this to retain the previous policy of declining online resets. |
| `true` | Require a fresh reset request on every Logon. Configure clients to request one before enabling this mode. |

**Client request.** For the [standard FIX reset handshake](https://www.fixtrading.org/wp-content/uploads/download-manager-files/FIX_Session_Layer_June_2020.pdf#page=25), the client sends a fresh Logon with `141=Y` and `34=1`. The gateway checks the session and configured credentials, resets only that client's store when persisting its acknowledgement, and replies with the same flags. Both sides continue at 2.

**Gateway offer in auto mode.** This is a compatibility feature tested with QuickFIX/Go v0.9.12 and QuickFIX/J 2.3.2. Check other clients before depending on it.

1. The gateway rejects the first low Logon with the expected and received numbers. Restore the original client store before reconnecting if you need replay.
2. If the next bound connection within five minutes also sends a low Logon against the same expected number, the gateway replies with `141=Y` and `34=1`. Both requests must pass the configured access checks, omit 141, be fresh and have increasing sending times. A corrected sequence, explicit `141=N`, failed password check or intervening invalid bound connection breaks the pair. A higher sequence follows ordinary FIX gap recovery.
3. The gateway keeps its old history and pauses routing for this client. It sends a TestRequest at sequence 2. The client's first message after reset must be a fresh Heartbeat at sequence 1 echoing the TestReqID within five seconds. Only then does the gateway replace that client's store and enable routing. The client's next outbound number is 2 and the gateway's is 3. Wait for this exchange before submitting orders.
4. A failed offer keeps the gateway's previous history. The client may already have erased its own. Verify both sides before resuming. Another automatic offer requires a successful ordinary or client-requested Logon, or a process restart. Success clears retry state. Restart discards pending retries. Upstream policy is independent.

Each accepted reset ends replay of that client's previous session. Reconcile missing reports or uncertain orders separately. If the reply is lost or a disk failure interrupts reset, verify both peers' state before resuming. Active sessions cannot be reset in place. Retired stores still require [offline maintenance](OPERATIONS.md). On passwordless loopback sessions any local process using that client's identity can request the reset. Use individual passwords, transport protection and trusted clients, or disable online resets.

## Per-client source IP restrictions

Use `allowed_ips` to restrict a client's FIX session to particular source addresses. It applies to writable and read-only clients, with or without TLS. For example, merge this entry into `downstream.clients`:

```yaml
- sender_comp_id: CLIENT_A
  password: {env: FIX_CLIENT_A_PASSWORD}
  allowed_ips:
    - "192.0.2.10"
    - "198.51.100.0/24"
    - "2001:db8::/48"
```

Replace these documentation addresses with the client's actual source IPs. Omit `allowed_ips` for no IP restriction; an explicit empty list (`[]`) denies all sources. Existing configurations keep their behavior. IP restrictions supplement the session allowlist and password checks; they do not replace authentication or encrypt traffic. Restart the gateway after changing the configuration.

Use a build containing this feature; older binaries reject the new YAML key. Local source changes do not update previously published container images.

Matching uses the TCP peer IP the gateway actually sees, before the connection is bound to the claimed FIX session or its Logon is processed. A mismatch closes that connection without a FIX Logout response or session sequence consumption. No FIX fields, forwarded-address headers or PROXY protocol data are trusted as source addresses. For direct internet connections this is normally the client's public egress address. NAT, Docker networking, VPNs and TCP proxies can change the address observed by the gateway; confirm it from a denial log when troubleshooting. Clients sharing one public IP cannot be distinguished by IP alone.

IPv4-mapped IPv6 addresses are normalized to IPv4 for matching. Mapped IPv4 CIDR prefixes must have at least 96 prefix bits; ordinary IPv4 CIDR notation is simpler. `::/0` matches IPv6 sources; use `0.0.0.0/0` for all IPv4 sources. Hostnames, wildcard patterns, ports, scoped IPv6 zones and invalid ranges fail configuration validation. Equivalent duplicate entries are rejected after CIDR host bits are masked. Separate overlapping ranges are allowed.

Each denied attempt for a configured client increments `fix_mux_ip_denials_total`. The `connection_ip_denied` warning contains `source_ip`, a hashed `session` label and a fixed reason. If the socket address is unavailable it fails closed and logs `source_ip: "unknown"`. The label identifies the claimed session, not an authenticated client. IP-denial logs have a separate global limit of one event per second; the next emitted event includes `suppressed_denials`. Every denial is counted, but suppressed source IPs are not retained. This limits log volume, not connection attempts. Raw IPs appear only in these diagnostic logs, not metric labels; protect log access and configure retention accordingly. Unknown sessions and TLS failures before the FIX session is identified are not included in this IP-policy counter.

## Configure a FIX session multiplexer for your counterparty

The gateway initiates **one** FIX 4.4 session to your counterparty and accepts separate FIX 4.4 sessions from your clients. Before starting, obtain the counterparty's host, port, your assigned SenderCompID, its TargetCompID, any logon credentials, and TLS requirements. Agree on the initial sequence numbers and message types with the counterparty. Use synthetic data for initial testing.

1. Copy `config/example.yaml` to a local file, for example `config/local.yaml`, and edit that copy. Paths in the configuration are resolved from the working directory; the commands below assume the repository root.
2. In `upstream`, set `host`, `port`, `sender_comp_id` (the gateway's identity assigned by the counterparty), and `target_comp_id` (the counterparty's identity). Set `tls_enabled: true` if the counterparty requires TLS. Configure credentials and certificates as shown below when required.
3. In `downstream`, set `target_comp_id` to the gateway identity your clients will use as their TargetCompID. Add a distinct `sender_comp_id` under `clients` for each client's SenderCompID. The list supports up to 128 entries, including disabled clients; connection limits are calculated from enabled clients. Choose separate persistent `upstream.store_dir` and `downstream.store_dir` directories protected from other users; preserve them across restarts.
4. Check `upstream.app_message_types` and `fanout.app_message_types` against the messages you need. The [example configuration](../config/example.yaml) lists the defaults and their meanings. Add other application types your counterparty uses, such as `Z` (Quote Cancel) in the appropriate direction. Unsupported downstream submissions receive a gateway-generated FIX error. Upstream types outside the fanout policy are dropped and counted.

   Set `upstream.reconnect_interval` to control the delay between ordinary exchange connection attempts, for example `60s` or `1m`. The default is 60 seconds (previous versions retried after one second); the minimum is one second. The first attempt is immediate. A provisional automatic reset retries once after one second. This controls the gateway's outbound exchange session. Downstream developers initiate their own connections and set their reconnect intervals in their own FIX clients; the gateway's concurrent connection limits do not rate-limit repeated attempts.

5. Validate and start the gateway:

   ```sh
   go run ./cmd/fix-multiplexer -config config/local.yaml -check-config
   go run ./cmd/fix-multiplexer -config config/local.yaml
   ```

   Validation checks the configuration schema and constraints; it does not prove credentials, certificates, connectivity, or a successful FIX logon. The daemon loads credentials, dictionaries and certificates when starting.
6. Configure each client's FIX initiator to connect to the configured `downstream.listen`. With the supplied example, client `DEV_A` connects to `127.0.0.1:9879` with `BeginString=FIX.4.4`, `SenderCompID=DEV_A`, and `TargetCompID=MULTIPLEXER`. The gateway presents the inverse identity on that session. Configure `DEV_B`, `DROP_COPY` and `QA_1` with their own sender IDs; `DROP_COPY` is read-only. Do not reuse one session identity for multiple simultaneous clients. Coordinate sequence numbers instead of enabling automatic resets.
7. In another terminal, check the upstream session and store health:

   ```sh
   go run ./cmd/fix-multiplexer -config config/local.yaml -probe live
   go run ./cmd/fix-multiplexer -config config/local.yaml -probe ready
   go run ./cmd/fix-multiplexer -config config/local.yaml -probe metrics
   ```

   `/live` indicates that management is serving. `/ready` succeeds when the upstream FIX session is logged on and required routing, storage and configured file outputs are healthy; it does not require every downstream client to be connected. If readiness fails, check the endpoint, CompIDs, credentials, TLS trust, counterparty session status and any `file_output_failed` event. If a client cannot log on, also check its allowlisted SenderCompID, TargetCompID, password and sequence numbers. Logs default to metadata.

### FIX credentials and TLS configuration

The following are **partial YAML examples** to merge into the matching sections of your local configuration. Set the referenced environment variables securely in the gateway process environment; do not put credential values in YAML or commit them. A `file` reference can be used instead of `env`, for example `password: {file: /path/to/mounted/secret}`. Credentials must be nonempty, at most 4,096 bytes, and free of FIX delimiter and newline characters.

```yaml
upstream:
  tls_enabled: true
  username: {env: FIX_UPSTREAM_USERNAME}
  password: {env: FIX_UPSTREAM_PASSWORD}
  tls:
    ca_file: /path/to/venue-ca.pem       # omit to use system roots
    server_name: fix.example.com         # must match the venue certificate
    # cert_file: /path/to/client-cert.pem # if the venue requires mTLS
    # key_file: /path/to/client-key.pem
downstream:
  clients:
    - sender_comp_id: DEV_A
      password: {env: FIX_DEV_A_PASSWORD}
```

For downstream TLS, set `downstream.tls_enabled: true` and provide `downstream.tls.cert_file` and `downstream.tls.key_file`. For mutual TLS, also set `downstream.tls.ca_file` and `downstream.tls.require_client_cert: true`; clients must trust the gateway certificate and present an accepted client certificate. The gateway verifies the certificate against its CA but does not bind it to a particular SenderCompID; a configured per-client password is checked separately in the FIX Logon. Without a password or mTLS, an allowlisted CompID alone is not a secret. An upstream TLS certificate is verified against the configured `server_name`, or the upstream host when that field is omitted.

### Allow developers to connect over a network

For a shared Docker server that developers connect to from their own machines, see the [Docker setup guide](DOCKER_SETUP.md) for image handoff, configuration, port mapping, and firewall requirements.

To opt in, set `downstream.listen` to a literal IP address reachable by your developers, such as an address on your private network. A wildcard such as `0.0.0.0:9879` listens on all IPv4 interfaces. For any non-loopback listener, startup requires a password reference for **every enabled client**. Each client identifies its FIX session with its unique SenderCompID and sends its own password in Logon tag 554. These passwords are independent of the upstream counterparty username and password. An optional separate developer username in tag 553 is not currently validated.

TLS is optional. Without it, FIX passwords and messages travel unencrypted and can be observed or altered by anyone with access to the network path; use an encrypted VPN and restrict network access. To enable TLS, add the certificate and key shown below and configure clients to verify the certificate.

```yaml
downstream:
  listen: 0.0.0.0:9879
  target_comp_id: MULTIPLEXER
  tls_enabled: true
  tls:
    cert_file: /path/to/gateway-cert.pem
    key_file: /path/to/gateway-key.pem
  clients:
    - sender_comp_id: DEV_A
      password: {env: FIX_DEV_A_PASSWORD}
    - sender_comp_id: DEV_B
      password: {env: FIX_DEV_B_PASSWORD}
  store_dir: ./state/downstream
```

This is a TLS-enabled replacement for the `downstream` section of the copied config. Provide the referenced secrets and certificate files to the gateway; each client must verify the gateway certificate and use the matching SenderCompID, TargetCompID and password. For plaintext FIX over an encrypted VPN, omit `tls_enabled` and the `tls` section. If running in Docker, mount the configuration, any certificates, secret references and durable state appropriately and publish only the intended FIX port. Docker networking, host firewalls and TLS certificate names must match the actual deployment; the management listener remains loopback-only.

Use a VPN or firewall to restrict access to trusted developers. The gateway does not yet provide per-IP login rate limiting, and its security review is incomplete; a TLS-enabled listener is not a public-internet security certification. By default, logged-on downstream clients receive allowed upstream broadcasts, including messages concerning other clients; per-client type filters can narrow what they receive. The local upstream bridge authenticates its engine connection but remains subject to local denial-of-service attempts. See the [security review](SECURITY_REVIEW.md).

### FIX recovery and troubleshooting

Downstream fanout is live-only: a disconnected client misses new broadcasts, while FIX resend can recover previously assigned messages still eligible under that session's store policy. The configurable downstream replay window defaults to eight hours; an expired replay requires coordinated reset or reprovisioning. A gateway-generated BusinessMessageReject during an upstream outage is not a venue execution report or acceptance. See [operations and recovery](OPERATIONS.md) for store protection, readiness, stale sessions, and crash recovery.

An upstream session Reject (`35=3`) generates a new gateway BusinessMessageReject (`35=j`) for each currently connected client, regardless of the application fanout allow/deny lists. Its `RefMsgType=3` identifies the exchange Reject, `BusinessRejectReason=0` means other, and `Text` labels available upstream RefSeqNum, RefMsgType, RefTagID, SessionRejectReason and exchange Text. The new message omits tag 45: the upstream sequence number is not a downstream sequence number. This is a shared diagnostic notice, not a claim that a particular client's order was rejected; upstream Rejects of session messages are also reported. Each supplied field is limited to 512 bytes, and exchange Text may contain sensitive details visible to all connected clients. Delivery is live-only and subject to queue and connection limits; monitor failure/drop metrics. Once assigned a downstream sequence number, ordinary downstream FIX resend applies.
