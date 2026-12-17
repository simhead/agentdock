# Phone status implementation plan

**Goal.** A local MCP client discovers `phone_status` and reads live Android status through the Kotlin service.

**Architecture.** The Android app's foreground service owns a Go child process. Inherited pipes carry newline-delimited JSON requests and replies. Go serves Streamable HTTP on loopback with a per-start development credential. Android packages the two components in one debug APK.

**Spec.** [High-level design](../../agentdock-high-level-design.md), MVP step 1.

1. Exercise discovery, authentication and `phone_status` using the real Go MCP SDK and a deterministic pipe responder.
2. Implement the Go route and pipe client. Exercise interrupted IPC and client rejection.
3. Package both components for Android and connect the foreground service to live OS status APIs.
4. Build the APK and exercise the call from a device or emulator when available. Record what was verified and provide reproducible commands.
