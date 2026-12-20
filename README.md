# GH MCP Server (KernelSU Module · ARM64)

Pure KernelSU root module (zero APK) hosting a GitHub MCP server (`gh_cli`, `gh_api`, `codespace_exec`, `codespace_file`) over embedded Tailscale `tsnet` Funnel.

- **Zero APK:** Managed natively via KernelSU WebUI (`webroot/index.html`).
- **Zero-reboot Hot-Update (~3s):** Tap **Обновить на лету** in WebUI (or the Action button in KSU Manager) to download the latest release, atomically swap binaries + WebUI + `module.prop`, and restart only the daemon.
- **Persistent state:** All config, Tailscale keys, and SSH keys live in `/data/adb/gh-mcp/`.
