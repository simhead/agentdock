# Embedded Funnel implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Serve the read-only OAuth MCP gateway directly from the AgentDock Android process over a public Tailscale Funnel.

**Architecture:** An explicit Android start mode loads an owner-provisioned OAuth configuration from private storage. The bundled Go gateway joins the tailnet with its own persisted node identity and passes Funnel requests to the existing OAuth handler, which reads through the existing Kotlin pipe bridge. The desktop edge and local developer gateway remain supported.

**Tech stack:** Kotlin foreground service, Go, tsnet, Streamable HTTP MCP, external OAuth issuer with RFC 7662 introspection.

**Spec:** [Deployment and pairing design](../../agentdock-high-level-design.md).

## Review focus

- Keep public exposure opt-in for each service start.
- Validate the issued Funnel hostname and bind OAuth metadata and audience to that origin.
- Preserve client, subject, scope, and Android package checks for every public preview.
- Keep credentials and Tailscale state in the Android app sandbox.
- Check local startup, public authorization, Android foreground lifecycle, and the real Muse client independently.

## Implementation and verification

- [x] Add a regression test for request-host binding and the protected route surface.
- [x] Implement an embedded Tailscale listener, Android network and certificate integration, and private owner provisioning.
- [x] Run Go tests and build the Android ARM64 APK.
- [x] Upgrade the Play emulator to AgentDock 0.2.0 and reach Tailscale sign-in.
- [x] Authorize the emulator node in the owner's tailnet.
- [x] Bind the issuer audience to the allocated Funnel resource and verify one read-only KakaoTalk preview.
- [ ] Connect Muse and independently confirm its OAuth and MCP results. The test client completed PKCE and read one real preview. Muse’s token request returned HTTP 403 before reaching the temporary issuer.
