# AgentDock

**Android assistant and MCP gateway** · High-level design proposal · 17 December 2026

## 1. Product and architecture

AgentDock is a proposed standalone Android app that gives agents one MCP endpoint for approved phone capabilities and connected services. The owner can also start a workflow inside the app and see its progress and results. Both entry points use the same tool permissions. The first workflow is a read-only morning brief combining phone notifications with an upstream calendar.

```mermaid
flowchart TB
    M["Muse / standard MCP client"]
    I["HTTPS ingress<br/>Private tailnet or enabled public Funnel"]
    C["Approved upstream MCP server<br/>Read-only calendar in the MVP"]
    subgraph P["AgentDock · Android APK"]
        G["Embedded Go gateway<br/>MCP server and client · tool registry · policy"]
        K["Kotlin app<br/>Owner UI · workflow runner · run journal"]
        A["Android tool adapters<br/>Status · notifications · optional screen read"]
        K <-->|"Authenticated local IPC"| G
        K -->|"Android permissions"| A
    end
    M <-->|"Streamable HTTP + OAuth"| I
    I <-->|"Relay HTTPS to the phone"| G
    G <-->|"Separate upstream credential"| C
```

**Gateway.** The Go process terminates MCP, validates the caller, applies tool policy, and routes each call to a native adapter or an owner-configured upstream MCP server. The same catalog backs Android-started workflows. Use the official Go SDK and negotiate protocol behavior with the client.

**Android app.** A Kotlin app owns permissions, setup, controls and the workflow runner. Keep task state in a local database and keep secrets in app-private storage protected by Android Keystore. The phone starts the gateway through a user-visible service. The deployment needs no desktop host.

[Go MCP SDK](https://go.sdk.modelcontextprotocol.io/protocol/) · [DroidPod deployment reference](https://github.com/HyunSeob/droidpod/blob/main/docs/development.md) · [Tailscale Funnel](https://tailscale.com/docs/features/tailscale-funnel)

<!-- pdf-page -->

## 2. Source layout

The project folder is `agentdock/`, and its Gradle project name is `AgentDock`. The Android module uses the Kotlin package and Gradle namespace `com.example.agentdock`. The tree shows the main sources and their supporting directories.

```text
agentdock/
|-- settings.gradle.kts
|-- app/
|   |-- build.gradle.kts
|   `-- src/main/
|       |-- AndroidManifest.xml
|       |-- java/com/example/agentdock/
|       |   |-- MainActivity.kt
|       |   |-- DockUi.kt
|       |   |-- GatewayService.kt
|       |   |-- FunnelSettings.kt
|       |   |-- NotificationBridge.kt
|       |   `-- PhoneStatus.kt
|       |-- kotlin/com/example/androidmcpgateway/
|       |   `-- DockNotificationListener.kt
|       `-- res/
|-- gateway/
|-- config/
|-- docs/
`-- scripts/
```

**Android module.** `MainActivity.kt` and `DockUi.kt` own the UI. `GatewayService.kt` starts the Go gateway and bridges tool requests to Android. `FunnelSettings.kt` handles endpoint and pairing setup. `NotificationBridge.kt` and `PhoneStatus.kt` implement the native reads.

**Go gateway.** `gateway/` contains the MCP server, Kotlin bridge client, Tailscale Funnel listener, and OAuth pairing and token storage. `config/` holds sample configurations, `scripts/` holds the command-line smoke test, and `docs/` contains implementation plans.

**Upgrade compatibility.** The APK retains the Android application ID `com.example.androidmcpgateway` to preserve app data, including the Tailscale identity and OAuth grants. The manifest retains the original launcher component through an alias. The small listener class under `kotlin/com/example/androidmcpgateway/` preserves Android’s existing notification access grant and delegates to the listener implementation in `com.example.agentdock`.

<!-- pdf-page -->

## 3. Muse integration and call sequence

**Pairing.** Validate the endpoint first with MCP Inspector. On a test phone, enable public Funnel for a cloud-hosted Muse client and share the HTTPS `/mcp` URL. Ask Muse to create a custom connector for that URL, then complete authorization through the gateway’s consent page. Start with the read-only profile. Confirm discovery, OAuth refresh and a tool call on the intended Muse account before treating it as supported.

**Example Muse prompt.** “Use AgentDock to check today’s calendar and recent phone notifications. Tell me what needs my attention.” The call sequence starts after pairing and illustrates two separate tool calls. Muse combines the returned data into a brief.

```mermaid
sequenceDiagram
    participant M as Muse connector
    participant F as HTTPS ingress
    participant G as Go MCP gateway
    participant A as Android service
    participant C as Calendar MCP server
    M->>F: tools/call<br/>phone_notifications
    F->>G: Relay bearer-authenticated request
    Note over G: Validate caller and tool access
    G->>A: Read allowed recent notifications
    A-->>G: Return filtered items
    G-->>F: MCP result
    F-->>M: Return notifications
    M->>F: tools/call<br/>calendar_list_events
    F->>G: Relay bearer-authenticated request
    G->>C: Call calendar tool<br/>Use upstream credential
    C-->>G: Return events
    G-->>F: MCP result
    F-->>M: Return events
```

**Android-started path.** The owner taps **Run morning brief**. The app records a run ID, calls the same approved tools through the gateway, and displays the result or a partial result with the unavailable source labelled.

**Provider boundary.** Meta documents custom connectors. Remote MCP and OAuth behavior for the chosen Muse account is an integration test. Pickle is a later candidate pending verification of a supported custom connection. A future model API can plan Android-started tasks through the same tool policy.

[Meta connector help](https://www.meta.com/en-gb/help/superintelligence/1687253048996149/) · [DroidPod client setup](https://github.com/HyunSeob/droidpod/blob/main/docs/setup.md#5-connect-a-client) · [MCP Inspector](https://modelcontextprotocol.io/docs/2026-07-28/tools/inspector) · [Pickle help](https://pickle.com/help/start/what-is-pickle)

<!-- pdf-page -->

## 4. Interfaces, permissions and recovery

### Tool routing

- **Inbound MCP.** Serve one Streamable HTTP endpoint with OAuth protected resource discovery. For each call validate the token audience, expiry and scopes, then apply the caller’s tool allowlist. Keep a default read-only pairing profile and provide per-client revoke.
- **Unified catalog.** Give phone and upstream tools stable names such as `phone_status`, `phone_notifications` and `calendar_list_events`. Validate arguments against the published schema. Expose only tools explicitly enabled by the owner. Record where each result came from so the runner can report partial results.
- **Outbound MCP.** Register one owner-configured HTTPS endpoint initially. Use a separate upstream credential for the owner’s upstream account. Verify the approved endpoint, bound request duration and response size, and keep downstream bearer tokens out of upstream requests. For v1, implement calls and tool discovery on both sides using the chosen SDK.
- **Phone execution.** Use a private authenticated channel between Go and Kotlin. Check permissions in the Android adapter before accessing data. When screen control is added, serialize UI actions and check that the intended app is still in front before acting.

### Workflow state and user control

- **Durable runs.** Store the run ID, initiator, step state and outcome. A run can be queued, running, awaiting approval, complete, failed or cancelled. On restart, resume safe reads. A write with uncertain delivery goes to reconciliation before any retry.
- **Approval for later writes.** Show the exact recipient or destination and action payload. Bind approval to that action and expire it. Before dispatch, recheck current policy and grant. Use an idempotency key where the destination supports one. Pause or revoke stops new calls and cancels in-flight work where the adapter supports cancellation.
- **Data handling.** Filter notifications by app before returning them and bound reply payloads. Treat screen text, notifications and upstream output as data. Log actions and outcomes with identifiers suitable for troubleshooting. Keep tokens, screenshots and message bodies out of routine logs.

### Deployment choice

Default to private access for local development. Enable public ingress on a dedicated test phone for the Muse pilot. The phone’s visible service reports connectivity and permissions, and the workflow resumes from persisted state after a restart. For a Play-distributed build, design around supported Android APIs and review Accessibility use early. Play restricts autonomous initiation, planning and execution via Accessibility for general-purpose apps.

[Go SDK authorization and security](https://go.sdk.modelcontextprotocol.io/protocol/#authorization) · [Android service start restrictions](https://developer.android.com/develop/background-work/services/fgs/restrictions-bg-start) · [Google Play Accessibility policy](https://support.google.com/googleplay/android-developer/answer/10964491?hl=en)

<!-- pdf-page -->

## 5. Step-by-step MVP plan

**MVP scope.** One owner uses one Android test phone and one read-only upstream calendar. The workflow starts from Muse or a button in the app. Keep arbitrary shell access, generic plug-in installation, autonomous screen actions and outbound writes for separate future decisions.

1. **Build a local vertical slice.** Create the Kotlin service and Go gateway. Implement `phone_status` end to end over the local bridge. Add a small deterministic test adapter so the same flow can also run without hardware. **Exit check:** MCP Inspector discovers and calls it, and a real phone returns permission and service status.
2. **Add owner pairing and exposure.** Add OAuth discovery, a short-lived pairing challenge, a read-only grant, and per-client revoke. Begin on the tailnet, then enable public Funnel on the test device for Muse. **Exit check:** approved client calls work, expired or revoked tokens fail, and the local bridge remains private.
3. **Add useful phone data.** Register the Android notification listener and return a bounded, app-filtered set of recent items. Surface disabled permission and disconnected states. **Exit check:** a test notification is returned, an excluded app’s notification is omitted, and permission removal produces an actionable response.
4. **Add a real upstream route.** Register a read-only calendar MCP service with its own credential. Import the approved tool’s schema under `calendar_list_events`. **Exit check:** the calendar and phone tools appear in one catalog, and a calendar timeout leaves phone tools usable.
5. **Ship the two morning-brief paths.** Pair Muse, run the example prompt, and implement a button with the same two reads in a fixed workflow. Persist results and label partial data. **Exit check:** the same test notification and calendar event appear through both routes, with their sources visible.
6. **Test recovery on a real phone.** Exercise revoked credentials, permission changes, poor network conditions, a stopped Android service, and process restart during a run. **Exit check:** the UI shows which dependency failed, a stopped or interrupted run can be recovered, and the owner can pause access from the phone.

**Next increment.** Add an optional read-only screen capability for the dedicated-device build, then one approval-backed action such as creating a calendar draft. Validate the approval and retry behavior before adding more actions or model-driven planning.

<!-- pdf-page -->

## 6. Android MCP alternatives

Repository stars are a public snapshot observed on 17 December 2026. They indicate GitHub interest and do not measure installations, production usage or security. The projects below cover different parts of the design.

### On-device gateway and phone servers

- **MBrain · 8 stars.** The closest gateway comparison. Its APK exposes phone capabilities and aggregates local HTTP MCP services and managed stdio processes behind a single endpoint. Its service registration and lifecycle are relevant to the proposed gateway’s integration with an owner-authorized remote HTTPS server. [MBrain repository](https://github.com/powercess/mbrain)
- **Android Remote Control MCP · 942 stars.** A more widely starred on-device phone server. It runs on Android, provides remote phone controls, and documents tunnel options and a privacy mode. Use it to compare deployment and pairing UX. Its repository uses GPL-3.0-or-later with an additional permission described in its license. [Android Remote Control MCP repository](https://github.com/danielealbano/android-remote-control-mcp)
- **droid-mcp · 78 stars.** An Android app and SDK with a broad device tool catalog and on-phone approvals. Its tool design and approval interactions are relevant to the local adapters. [droid-mcp repository](https://github.com/stixez/droid-mcp)
- **DroidPod · 449 stars.** The baseline for a small APK with embedded Tailscale, OAuth, Accessibility and notification access. Its documented tool surface focuses on the phone. [DroidPod repository](https://github.com/HyunSeob/droidpod)

### Higher-adoption references for adjacent roles

- **Mobile MCP · 11.4k stars.** A host-side server for Android and iOS automation. Its Android real-device setup uses ADB and authorized debugging. Useful for comparing screen tools and for developer testing. [Mobile MCP repository](https://github.com/mobile-next/mobile-mcp)
- **IBM Context Forge · 5.0k stars.** A general-purpose MCP gateway for upstream aggregation, discovery and policy. Useful as a server-side design reference if central administration becomes important. [IBM Context Forge repository](https://github.com/IBM/mcp-context-forge)

**Design choice.** Build a thin on-phone router for the first release. Use MBrain as the closest aggregation reference, DroidPod and Android Remote Control MCP for deployment comparisons, and Context Forge for gateway patterns. A hosted gateway with a phone worker is a later option if multi-device management or availability becomes more important than keeping the control plane on the phone.

*Research basis.* This comparison uses the projects’ public repositories and documentation. No alternative APK or Muse integration was run for this proposal.
