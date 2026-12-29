# Acceptance evidence and remaining work

`TestBuildIdentity` checks release metadata, development revisions, local modifications and missing source information. `TestStartupDiagnostics` and `TestStartupEndpointPrivacy` check thresholds, session labels, client policies and secret exclusion. A local Docker build with synthetic release metadata matched its OCI labels, CLI banner and startup events. Both masked and explicitly visible test hosts passed offline container liveness checks. Publication requires an explicit release tag.

`TestReleaseWorkflow` runs the tag selection and publication scripts on Linux with fake Git and Docker commands. Cases include numeric version order, older versions, matching retries, conflicting revisions, registry failure and invalid tags.

`TestExtendedOrderSessions/proxy` checks masked order and execution report traces on both FIX sessions, socket writes, a large order spanning TLS records and multileg replay. `TestTrace*` covers masking, malformed or ambiguous content, split and combined writes, correlation bounds and recovery after failures. `TestWriteObservationReportsActualSocketFailure` exercises an actual closed connection. These tests use synthetic messages and local peers.

Live reset I12b uses a local scripted FIX peer. `TestUpstreamResetOnWire` verifies the disabled default, a same-socket acknowledgement at 1, a TestRequest and Heartbeat at 2, and the next connection at 3. A simulated acknowledgement queue failure instead reconnects on the old counters. `TestLiveResetSafeguards` covers stale, replayed and repeated requests, pending frames, disconnects, timeouts, commit failure, visible submission rejection during reset and downstream isolation. `TestPauseUpstreamDrainsExistingSend` tests an active send racing a pause. The offline runtime image passed the three-client demo and a separate startup and liveness check with live resets enabled. Counterparty support and receipt of a locally acknowledged reset remain unverified.

`TestUpstreamResetOnWire` checks the one-second retry for an unexpected 1, successive low replies above 1, explicit and implicit confirmation at 1, refusal, silent close and counter catch-up. A scripted venue also advances to 4, fills the requested gap and answers a challenge. A subsequent order, resend and execution report cross local FIX connections. Only the new order replays, with 43 and 122. A wrong challenge response keeps routing offline.

`TestProvisionalUpstreamRecovery` covers failed synchronization and commit. `TestUpstreamHoldAcrossRestart` reopens a file store and tests the hold across a restart and policy changes. `TestLowLogonRetryRequiresFreshRestart` checks rearming. `TestReplayMetadataRespectsRedaction` covers the replay fields. Live counterparty behavior remains unverified.

The December 22 recovery and diagnostics checks passed formatting, vet, unit tests, Linux race tests including socket integration, the routing soak and the six-package coverage gate (FIX adapter 91.3% on Linux). The local runtime image passed configuration validation and the offline three-client demo. With debug logging enabled and the upstream unreachable, the container emitted a separate transport warning and outbound Logon event, passed the live probe and stopped during backoff.

`TestApplicationValidation` checks mode selection. The `TestProxy` cases cover scalar extensions, missing business fields, duplicate fields, malformed groups, header values and Logon requirements. `TestExtendedOrderSessions` compares default proxy and strict modes, including a genuine upstream ResendRequest for a two-leg order in proxy mode.

`TestOrderPolicyDefaultsAndOverrides` checks omitted, explicit and empty submission lists. `TestOrderDictionaryValidation` checks standard and extended validation, including missing and misordered legs. `TestExtendedOrderSessions` (integration) sends synthetic D, G, F, AB and AC messages through loopback FIX sessions and checks a returning execution report. These tests use QuickFIX/Go peers and do not establish live counterparty compatibility.

Downstream U21/I12 tests cover client-requested and gateway-offered resets. A QuickFIX/Go client with all reset switches disabled sent 71 when the gateway expected 2818. The first Logon failed. The retry completed the TestRequest exchange and the gateway returned the expected upstream-outage reject at 3 referencing the client's order at 2. QuickFIX/J 2.3.2 also recovered automatically, submitted an order and received the next report at 3. Both other Java clients continued their sequences.

The scripted loopback test verifies password failure interrupts the retry pair, routing stays disabled during the offer, a wrong Heartbeat preserves replay and repeated mismatches cannot cause a reset loop. An explicit client reset still works afterwards. Unit tests cover expiry, duplicate or stale requests, successful recovery clearing the retry state, failed storage, premature orders and diagnostic redaction. Both independent fixtures use synthetic peers. Other client libraries and the deployed client settings remain unverified.

Upstream reset verification (U21/I12) passed with synthetic local peers. Socket tests exercise the new `auto` default for a confirmed reset and ordinary connection loss. They also cover refusal with original sequence continuation and each unconditional lifecycle setting. Configuration tests verify the default, explicit overrides, and compatibility when logout or disconnect resets are enabled. Unit tests include identity, timestamp, replay, session isolation, retry limits, secret handling and a failing store during commit. Counterparty compatibility and crash recovery during file-store reset remain unverified.

Formatting, vet, unit tests, example validation and the short coverage gate passed. A clean Linux builder passed `go test -race ./...`, race-enabled integration, routing soak and the Dockerfile test stage. Linux short coverage was config 99.2%, gateway 99.1%, FIX adapter 91.4%, sessions 100%, retention 92.6% and file output 97.6%. The runtime image passed packaged configuration validation and the three-client demo with external networking disabled.

This checkpoint records executed coverage, not a claim that every variant of every test-plan row has shipped. Fast coverage excludes tagged real-socket integration and soak runs. The core package coverage gate requires at least 90% statement coverage for config, gateway, fixadapter, sessions, retention and fileoutput.

File-output verification: native formatting, `go vet ./...`, `go test ./...`, short coverage/gate, example configuration validation and `go test -tags=integration ./...` passed. Coverage: config 99.1%, gateway 97.3%, fixadapter 91.0%, sessions 100%, retention 91.1%, fileoutput 97.1%, observability 100%. New fileoutput coverage is included in the mandatory gate. Native race checks were attempted with default settings and explicit cgo; the host lacks `gcc`. Docker test-target build failed at the engine API with HTTP 500. The Compose smoke attempt remained unresponsive and was canceled; no container/race pass is claimed for this feature.

The file-output socket test proves capture with no logged-on downstream clients. The persistent-restart test now verifies one capture despite a downstream resend, a new output file after restart, and a genuine missing upstream report recovered with `PossDupFlag=Y`, matching original sending time and sequence in both the visible record metadata and decoded raw snapshot. Storage tests cover JSON/base64 binary fidelity, absent/N/Y flags, filtering, leases, bounded inventory/retention, size/day rotation, failure injection, concurrent close and drain. An initial no-client test used a peer-only sequence wait helper on the gateway's different store type; it was corrected to synchronize on the injected capture callback and the full suite then passed. Earlier Linux race/container evidence below remains historical.

Current source-IP feature checks passed natively: formatting, vet, unit tests, short coverage/gate, configuration validation and the full tagged FIX integration suite. Coverage: config 99.4%, gateway 97.3%, fixadapter 90.7%, sessions 100%, retention 91.1%; observability 100%. Race verification for this change is blocked: native Windows testing reports that cgo is required, and the Docker test target cannot connect because the engine returns HTTP 500, including after starting Docker Desktop. The Compose smoke command also failed at the engine API before any container started. Prior Linux race/container evidence below is historical, not verification of this feature.

## Unit evidence

| Test plan | Evidence |
|---|---|
| U01–U02 | Config table: malformed/unknown/oversized YAML, endpoints, identity, limits, versions, secrets and retention validation. |
| U03 | Registry authorization/disable/generation tests; transport duplicate binding and connection budget tests. |
| U03a | IP policy syntax/list bounds, normalization, YAML omitted/empty preservation, matching for IPv4/IPv6/mapped IPv4 and range boundaries, missing socket source, client isolation, duplicate binding, reconnect, disabled clients, independent compiled policy and concurrent denial tests. |
| U04–U06 | Core forwarding/fanout fakes; adapter business-ID and independent-copy tests. |
| U07–U08 | Nested groups, duplicate values, customized dictionary order, scalar extensions, encoded text, raw wire round-trip and session-header isolation. Embedded-SOH EncodedText is explicitly unsupported. |
| U09–U10 | Administrative MsgType exclusion, allow/deny policy and callback routing tests. |
| U11–U14 | Outage errors, failed recipient, slow consumer, queue/byte budget, serialized upstream worker and per-session workers. |
| U15 | Concurrent registry and queue-credit tests; full Linux race runs include real sockets. |
| U16–U17 | HTTP health/metrics table, readiness-store health, metadata logger and interpolated-secret suppression tests. |
| U17a | IP diagnostics verify raw observed address, hashed claimed-session identity, fixed reason, independent log throttling, suppression summary and exact concurrent denial counts. |
| U18–U21 | Fake-clock TTL, active-session protection, offline leases, dry-run, persistent retirement, corruption/budget/metadata failures, reset and cleanup lifecycle regressions. |
| U22 | Valid inbound PossDup forwarded; outbound ToApp replay never routes; replay cannot be rejected merely for queue credit. |

## Real-socket and operational evidence

| Test plan | Status |
|---|---|
| I01–I04 | Three clients / one upstream; unchanged orders and custom tags; grouped broadcasts with independent headers; unknown-order reports accepted by the sample. |
| I05 | Logout, live-only exclusion and durable client reconnect; first subsequent report is new, with no offline backlog. |
| I06–I07 | Real downstream ResendRequest with replay flags; genuine missing upstream sequence recovered through engine resend, without routing outbound callbacks. |
| I08 | Graceful persistent restart plus subprocess hard kill; conservative stale-lease recovery and increasing restored sequences. |
| I09 | Real upstream disconnect, not-ready and gateway-identified standard FIX BusinessMessageReject. |
| I10 | Unknown CompID, verified upstream hostname, downstream mTLS success/failure, and configured-client password success/failure over both plaintext and TLS sockets. Additional combined authentication variants remain useful. |
| I10a | Local plaintext/TLS sockets verify matching and mismatched IP policies, explicit deny-all, password enforcement for matching sources, denied sockets closed before Logon, unconsumed session sequences and diagnostic/counter output. Durable restart/resend test now uses an allowed source policy across reconnect/restart. No public-host testing is implied. |
| I11 | Upstream session Reject generates a new diagnostic `j` for two live FIX clients, bypassing an ordinary `j` deny policy and omitting downstream RefSeqNum. |
| I11a | Real oversize transport disconnect; connection count, byte limits, slow consumer and queue saturation tested with controlled transports/fakes. Sustained socket backpressure stress remains open. |
| I12 | Defaults disable daily/logon/logout/disconnect resets; explicit offline reset and retirement enforced. Custom daily schedules are not exposed in v1. |
| I13 | Go wire parser and all three peers verify groups/custom tags; independent QuickFIX/J 2.3.2 peers also passed groups/custom scalar and independent session identities. |
| I14–I15 | Container liveness, not-ready without upstream, metadata metrics and SIGTERM exit 0; race/cleanup tests and no raw credential logging. |
| I16 | Budget/write/metadata/corruption, partial fanout and hard crash injected; physical disk exhaustion during a real socket flood remains open. |

Per-client subscriber integration tests also cover a real `AE` trade report with a repeating group, read-only and receive-filter policies after reconnect and gateway restart, live-only exclusion, and resend of an already delivered report. The broader subscriber matrix still has explicit real-session `F`, unlisted-type and admin TestRequest cases outstanding; see [subscriber task](CODEX_PER_CLIENT_DROP_COPY.md).

## Fuzz, soak and interoperability

- Message-copy fuzzing executed in bounded native runs; final milestone run counts are in IMPLEMENTATION_STATUS.md.
- Core soak passed: 50,000 upstream submissions, 490,000 fanout attempts, ten clients and 100 disconnect/reconnect cycles, including recipient failures. Both native and race runs passed. This uses injected senders; it is not a 50,000-message socket throughput claim.
- Extended race-enabled socket soak passed: 50,000 orders and reports, ten durable socket clients, 100 reconnects, 499,900 report deliveries, no forwarding failures, and zero routing/engine pending bytes after shutdown. Elapsed 221.7s on this development machine; this is observational, not a performance guarantee. Offline prune reduced downstream store bytes from 103,501,141 to 820, preserving upstream history. Container limits: 1GiB RAM and 512MiB temporary filesystem. This run exercises live-only reconnect, not sustained malicious slow-reader traffic or physical disk exhaustion. Separate earlier hard-kill tests cover process recovery.
- Following the Logon-store security change, the same extended race-enabled socket soak passed again in 223.09s with 50,000 orders/reports, ten clients, 100 reconnects and 499,900 report deliveries; offline downstream store cleanup reduced 103,499,738 bytes to 818 bytes. No public-internet or malicious slow-reader test is implied.
- Initial soak attempts timed out because GOTMPDIR moved Go 1.27 test stores onto Docker overlay storage instead of the intended tmpfs. The documented command uses an executable tmpfs for test binaries and data. No timeout run is counted as a pass.
- Independent QuickFIX/J 2.3.2 passed three-client orders, grouped/custom-tag fanout, PossDup, admin isolation, genuine resends in both directions, durable reconnect and live-only delivery against the real Go daemon. See interop/quickfixj/README.md.
- Upstream reconnect interval configuration and validation are covered by unit tests; a local socket test confirms that successive attempts after disconnection respect a configured two-second interval.
- GitHub Actions run 16 timed out during QuickFIX/J initialization. The log does not identify which logon was missing, but the fixture starts the gateway before the mock acceptor and previously used the 60-second default retry. Delaying the mock acceptor reproduced the same initialization failure locally; setting a one-second fixture retry made both the delayed and ordinary checks pass. A configuration regression test preserves the test-only retry setting. GitHub Actions run 17 passed the interoperability job and all other jobs triggered on push.
- The owner chose Apache 2.0 for the project; no public release or tag is authorized. Remaining variants in the table are not covered by a broad production-readiness claim.
- A clean local clone at the checkpoint now identified as 612b49b (after history cleanup) passed the documented network-isolated Compose demo with exit 0. Its executable matched the inventory recorded at that checkpoint; the inventory has since been regenerated for newer builds. GitHub Actions has since run remotely; see the interoperability initialization note above.
