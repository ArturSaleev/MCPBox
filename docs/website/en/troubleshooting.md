# Troubleshooting: simple checks first

[Documentation](README.md) | [Русский](../ru/troubleshooting.md)

When something does not work, do these checks in order. Most issues are an incorrect URL, a stopped server, or a blocked port.

## 1. MCPBox does not start

| What you see | What to do |
| --- | --- |
| Port already in use | Choose another admin or MCP port, or stop the process using the port. |
| Cannot write database or files | Give the MCPBox service account read/write access to its application and knowledge-base folders. |

## 2. The admin page does not open

Confirm MCPBox is running. On the same server, open `http://127.0.0.1:38181/`. If that works but your own computer cannot open it, this is expected: the admin UI is private by default. Use a VPN, SSH tunnel, or approved reverse proxy instead of opening the port to the internet.

## 3. An MCP client cannot connect

Check the project MCP URL, including its project token. Then check whether the MCP server is enabled and healthy in the project. For an external client, confirm the HTTPS reverse proxy, firewall, and certificate. If bearer authentication is enabled, make sure the client has the correct project credential. Legacy PolicyBox projects need [migration](policybox-migration.md).

For ChatGPT OAuth connections, inspect the `outcome` field in MCPBox **Logs**:

- For `redirect_uri_mismatch`, open **Logs → ChatGPT connection failed → Review connection**. An administrator must verify the address against a trusted ChatGPT source before selecting **Approve address**. Retry sign-in. Only the latest request within 30 minutes with a simple HTTPS path on `chatgpt.com` and no parameters is eligible. Never approve an unfamiliar address. The original address and token remain valid. Existing `https://chatgpt.com/connector/oauth/<id>` connections also accept the new default automatically.
- `no such table: project_oauth_clients` means an older process is still running after the update. Restart MCPBox; startup will create the table or safely migrate it from the former name while preserving existing clients.

## 4. A Marketplace package fails

Read the server health error and Logs. Verify that the package’s runtime exists on the MCPBox server, its credentials are valid, and the service account can run its command. Remove a failed test package before retrying with different credentials.

## 5. Knowledge-base search is poor or empty

Check that the collection contains supported files and that text can actually be extracted. Scanned PDFs often need OCR before indexing. Reindex after changing source documents. Keep unrelated documents in separate collections and ask users specific questions that include useful names, dates, or terms.

## 6. RagBox cannot be saved

Confirm the base URL is reachable from the MCPBox server, not only from your laptop. Recheck tenant ID and tokens, then use the integration status. Never paste a token into a public chat or a shared screenshot.

## What to send to support

Send the product version, operating system, time of the error, relevant log entry, and a description of the action that failed. Remove passwords, bearer tokens, API keys, and personal data first.

## OAuth discovery or the copied MCP URL uses the wrong address

Set a valid `MCPBOX_PUBLIC_MCP_URL` in the running service environment and restart MCPBox. Use an HTTPS origin without a project path. The UI uses the backend-provided preferred URL; it does not infer the MCP address from the admin panel's HTTPS port.

Check that your proxy preserves `/mcp/`, `/.well-known/`, and `/oauth/` and forwards all three to the MCP listener. With separate listeners, OAuth discovery on the admin port returns 404 by design. See [public URL configuration](configuration.md).

## Claude or another client cannot list tools

In the project log, find `mcp_request` and match events by `request_id`. Each upstream operation has an `mcp_upstream_request` and an `mcp_upstream_result`. The final `mcp_result` reports the outcome inside MCPBox, elapsed milliseconds, response bytes and the item count for successful lists. It does not confirm delivery to the client.

- `unsupported` is acceptable for optional resources or prompts. Check the final list.
- `canceled` means the request was canceled. Check the client and proxy timeouts.
- `timeout` indicates an expired deadline. Each server has 10 seconds for all pages of a list. Initialization takes at most 10 seconds within the remaining budget. Individual upstream tool calls have a two-minute limit. A local timeout marks the server as `failed`. Check its health, restart the process if necessary and run another health check. A tool may have performed its action even if the client disconnected.
- `http_503` and similar codes refer to the upstream HTTP response. An `initialize_` prefix identifies a connection setup failure.

New failed metrics record `success=false`. For older records also check `error_detail`. Upstream tool audit events now omit arguments and resource read events omit URIs. Historical events may still contain these values.
