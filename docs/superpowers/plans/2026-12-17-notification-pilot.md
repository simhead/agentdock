# AgentDock notification pilot implementation plan

1. Add a provider-neutral notification MCP tool. Verify discovery, request bounds, package filtering and bridge error handling with the existing pipe integration fixture.
2. Add an Android notification listener and owner-managed package allowlist. Query active notifications only, return bounded previews and expose no notification actions.
3. Add an opt-in HTTPS edge for remote agents. Verify each OAuth token through an external issuer, check its resource audience, expiry, read scope and explicit client/owner/package grant, and call the private local MCP endpoint with a separate credential.
4. Test OAuth denial cases and independent agent grants, build the APK, and exercise live notification delivery on the emulator. Document deployment and the remaining live Muse and KakaoTalk checks.
