# On-device OAuth implementation plan

**Goal:** Pair an OAuth client to AgentDock over its existing Funnel and read one allowed notification without an external issuer.

**Architecture:** Add an opt-in embedded issuer to the Go gateway. Android generates a short-lived one-use owner code. The issuer validates a registered client, redirect, resource, and S256 challenge before pairing. It issues short-lived in-memory bearer tokens and uses the existing read-only MCP policy and Android allowlist.

- [x] Add tests for exact callbacks, pairing, code replay, PKCE, and MCP authorization.
- [x] Add OAuth discovery, authorization, and token endpoints to the existing Funnel origin.
- [x] Add Android standalone start and owner pairing controls, preserving external issuer mode.
- [x] Build and install, then verify the same Funnel URL with a separately registered test client.
- [x] Complete Muse authorization and verify a real KakaoTalk preview. The emulator audit recorded `agentdock-muse` reading one `com.kakao.talk` preview through the existing public Funnel.
