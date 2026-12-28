# Connect an MCPBox project to ChatGPT

[Documentation](README.md) | [Русский](../ru/chatgpt.md)

This guide lets ChatGPT use the tools that you configured inside one MCPBox project.

## Local clients: connect directly without Tailscale

When MCPBox and an installed AI client application run on the same computer, use the local project URL:

```text
http://127.0.0.1:38182/mcp/<project-token>
```

The project owner has verified this scenario with the **locally installed Qwen Studio application**. This verification does not cover the Qwen Studio web version. Configure the URL and the project's authentication method in the application's MCP settings.

On another computer, `127.0.0.1` refers to that computer itself: use a reachable network address of the MCPBox host and the appropriate listener/firewall settings. This is separate from the cloud-hosted ChatGPT connection described below.

## Before you start

You need:

- a working MCPBox project with at least one tested MCP server;
- a public HTTPS address for its MCP endpoint, for example `https://mcp.example.com/mcp/<project-token>`;
- project **Bearer authentication** enabled; and
- access to ChatGPT developer mode or custom apps in your ChatGPT plan/workspace.

ChatGPT connects to remote MCP servers, not directly to a private localhost or on-premises address. If your MCPBox server is private, use an approved secure tunnel or network design rather than opening the admin interface to the internet. OpenAI’s current guidance on developer mode and remote MCP apps is available in the [ChatGPT Help Center](https://help.openai.com/en/articles/12584461-developer-mode-and-full-mcp-connectors-in-chatgpt-beta).

## Tailscale Funnel: one way for cloud-hosted ChatGPT to reach local MCPBox

**Tailscale is not required to use MCPBox.** It is one way to make a local MCP endpoint reachable by cloud-hosted ChatGPT. If you already have a public HTTPS endpoint, use it directly. Local MCP clients do not need a tunnel.

For the “cloud-hosted ChatGPT → local MCPBox” scenario, we recommend **Tailscale Funnel**. It provides a public HTTPS URL and proxies requests to the MCP listener without a separate domain or reverse proxy setup.

1. Install Tailscale on the MCPBox machine and sign in to your tailnet. Funnel requires MagicDNS, HTTPS certificates and permission in your tailnet policy; the CLI may prompt you to enable the required settings on first use. See [Tailscale Funnel requirements](https://tailscale.com/docs/features/tailscale-funnel).
2. Start MCPBox and enable project **Bearer authentication**. Confirm that the MCP listener is running on local port `38182`.
3. On the same machine, run:

   ```bash
   tailscale funnel 38182
   ```

4. Copy the HTTPS address printed by the command and append the project path. For example, if the address is `https://my-machine.example.ts.net`, enter this in ChatGPT:

   ```text
   https://my-machine.example.ts.net/mcp/<project-token>
   ```

`38182` is the local MCPBox port, not the public HTTPS port: do not append `:38182` to the public URL. Substitute your configured MCP port if different. Publish the MCP listener on `38182` and keep administration on `38181` private.

Without `--bg`, keep the command running; for background operation use `tailscale funnel --bg 38182`. Check with `tailscale funnel status`. Disable this publication with `tailscale funnel 38182 off`. Both MCPBox and Tailscale must remain running.

Funnel exposes the address to the internet; MCPBox supplies authentication. Ordinary `tailscale serve` restricts access to the tailnet and does not replace Funnel for cloud-hosted ChatGPT. Once you have the URL, continue with OAuth setup below.

[Local-server publishing example](https://tailscale.com/docs/reference/examples/funnel) · [Commands and background mode](https://tailscale.com/docs/reference/tailscale-cli/funnel).

## Configure the public origin

After obtaining the public HTTPS address, set `MCPBOX_PUBLIC_MCP_URL=https://mcp.example.com` in the MCPBox service environment, replacing the example with your actual origin, and restart MCPBox. For systemd, add `Environment="MCPBOX_PUBLIC_MCP_URL=https://mcp.example.com"` in the service override. Do not include `/mcp/<project-token>` in this variable.

Forward `/mcp/`, `/oauth/`, and `/.well-known/` to the MCP listener, preserving the paths. If your proxy or tunnel uses path-specific rules, check that it does not strip these prefixes. OAuth routes belong to port `38182`, not the admin port `38181`.

Check that `https://mcp.example.com/.well-known/oauth-authorization-server` returns metadata with the public HTTPS origin. A protected MCP request without credentials should advertise a public, project-specific `resource_metadata` URL in `WWW-Authenticate`. The project URL displayed and copied in the UI should also use this origin, regardless of the admin panel address. See [configuration](configuration.md).

## Step 1: prepare the MCPBox project

1. Open the project in MCPBox.
2. Enable **Bearer authentication**.
3. Confirm that the project MCP endpoint is available through public HTTPS.
4. Keep the project token and OAuth client tokens private. Do not put them into a prompt or screenshot.

MCPBox includes OAuth discovery and authorization endpoints for this flow. Create a separate named OAuth client for each ChatGPT user or app. Each client has its own callback URL and token, and its name is shown as the actor in MCPBox **Logs**.
Protected-resource metadata is only advertised for a project with **Bearer authentication** enabled. A public MCP project does not advertise OAuth, so local clients such as LibreChat can connect without a false authentication prompt.

## Step 2: create the ChatGPT app

In ChatGPT, open **Settings → Apps → Create**. In a Business, Enterprise, or Edu workspace, an administrator may first need to enable developer mode and grant you permission.

Enter the public MCP endpoint URL, choose OAuth authentication if ChatGPT asks for it, and start the tool scan.

## Step 3: create an OAuth client in MCPBox

Keep the current ChatGPT setup open, then:

1. Open the target project in MCPBox.
2. Select the users icon next to the connection information.
3. Select **OAuth connections → ChatGPT** and enter a unique name. MCPBox supplies `https://chatgpt.com/connector_platform_oauth_redirect`. Choose **Other** for a manual address.
4. Create the client, reveal its token with the dedicated action, and copy it.
5. Return to the same ChatGPT setup: use the client name as the OAuth client ID and its token as the OAuth client secret.
6. Keep the public MCP endpoint as the resource/server URL and wait for tool scanning to finish.

The callback URL is stored in the database but is not displayed after creation. The token is also hidden until explicitly revealed. The table only shows the client name, status, creation date, and management actions.

For `redirect_uri_mismatch`, open **Logs → ChatGPT connection failed → Review connection**. An administrator must verify the address against a trusted ChatGPT source before selecting **Approve address**. Retry sign-in. Only the latest request within 30 minutes with a simple HTTPS path on `chatgpt.com` and no parameters is eligible. Never approve an unfamiliar address. The original address and token remain valid. Existing `https://chatgpt.com/connector/oauth/<id>` connections also accept the new default automatically.

## Step 4: test safely

Create the app as a draft first. In a new ChatGPT conversation, select the app with `@` or from the tools menu and ask for a harmless read-only action. Check MCPBox **Logs** to confirm the request arrived. Only then allow more tools or publish the app to other workspace users.

## Safety checklist

- Connect only an MCPBox server that your organization owns and has reviewed.
- Start with read-only tools; review write tools carefully.
- Use a separate project for the ChatGPT connection if it needs a smaller tool set than internal users.
- Disable or delete the individual OAuth client if its token was exposed or an employee leaves.
- Review tools again after an MCP package or server is updated.

ChatGPT app features, plan availability, and screens can change. For the latest workspace rules, see [Apps in ChatGPT](https://help.openai.com/en/articles/11487775-connectors-in-chatgpt).

Funnel on the same machine works with `127.0.0.1:38182`; it does not require binding to `0.0.0.0`. See [network configuration](network-access.md).

## Personal Claude connections alongside ChatGPT

Use the public HTTPS project endpoint and enable Bearer authentication. Keep your existing ChatGPT settings.

1. Next to the project endpoint, open **OAuth connections → Claude**. Enter a person's name, unique within the project, and select **Add connection**. MCPBox supplies the callback `https://claude.ai/api/mcp/auth_callback`.
2. Copy the Client ID from the row. Use the eye button to reveal the Client Secret. Share the MCP endpoint and this personal pair through a secure channel. Keep the project Bearer token private.
3. In the [Claude connector settings](https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp), select **OAuth → Your own OAuth client** and enter the issued credentials. Create one connection per person.
4. Invoke a tool. In Logs, check the name, the `mcp_tools_call` event and its `mcp_result` with the same `request_id`. The `oauth_client_id` field identifies the connection record. People sharing a credential pair appear under the same name.
5. Pause a connection to block new requests using its token. To replace a compromised secret, delete and recreate the connection. Shared project credentials remain valid independently.

Claude's generated Client ID identifies the project even when `resource` is absent. Conflicting project references are rejected. For ChatGPT the connection name remains the Client ID. All connections to a project share the project's enabled tools.
