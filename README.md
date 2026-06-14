# reddit-mcp-go

A Model Context Protocol (MCP) server for interacting with Reddit — fetch posts, comments, user info, and **create content** — written in Go.

[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go)](https://go.dev)

## Features at a Glance

- **Full read + write coverage** — browse, search, analyze, post, reply, edit, delete
- **Anonymous mode** — no credentials needed, but best-effort: Reddit increasingly throttles or `403`s unauthenticated traffic, especially from cloud/datacenter IPs
- **OAuth support** — the reliable path: 100 queries/min on Reddit's free **non-commercial** tier with a registered app
- **Safe mode on by default** — write rate limiting + duplicate detection protect your account
- **Bot disclosure footer** — optional, for Reddit Responsible Builder Policy compliance
- **Adaptive response cache** — in-memory, byte-bounded LRU with per-endpoint TTLs
- **Single static binary** — no Node, no npm; distroless Docker image under 15 MB

## Tools

All 17 tools.

### Read-only Tools (11)

| Tool                      | Description                                                                 |
| ------------------------- | --------------------------------------------------------------------------- |
| `test_connection`         | Test the server connection and configuration (no network call)              |
| `get_reddit_post`         | Get a specific Reddit post with engagement analysis                         |
| `get_top_posts`           | Get top posts from a subreddit or the home feed                             |
| `browse_subreddit`        | Browse a subreddit/home feed by sort (hot, new, top, rising, controversial) |
| `get_user_info`           | Get detailed information about a Reddit user with activity analysis         |
| `get_user_posts`          | Get posts submitted by a specific user                                      |
| `get_user_comments`       | Get comments made by a specific user                                        |
| `get_subreddit_info`      | Get subreddit details, statistics, and community analysis                   |
| `get_trending_subreddits` | Get currently trending subreddits                                           |
| `search_reddit`           | Search Reddit for posts, subreddits (`type=sr`), or users (`type=user`)     |
| `get_post_comments`       | Get comments from a specific post with threading                            |

### Write Tools (6 — require `REDDIT_USERNAME` and `REDDIT_PASSWORD`)

| Tool             | Description                                                         |
| ---------------- | ------------------------------------------------------------------- |
| `create_post`    | Create a new post in a subreddit (text or link)                     |
| `reply_to_post`  | Post a reply to an existing post or comment                         |
| `edit_post`      | Edit your own Reddit post (self-text only, titles cannot be edited) |
| `edit_comment`   | Edit your own Reddit comment                                        |
| `delete_post`    | **Permanently** delete your own post (cannot be undone)             |
| `delete_comment` | **Permanently** delete your own comment (cannot be undone)          |

Write tools also need a Reddit app (`REDDIT_CLIENT_ID` / `REDDIT_CLIENT_SECRET`) — Reddit's write endpoints require an OAuth token. The server tells you exactly what's missing instead of failing with an opaque HTTP error.

## Quick Start

### Try it with zero setup (anonymous, read-only)

```bash
REDDIT_AUTH_MODE=anonymous reddit-mcp-go
```

(Or without installing first: `REDDIT_AUTH_MODE=anonymous go run github.com/ngoldo/reddit-mcp-go/cmd/reddit-mcp-go@latest`)

> **Anonymous is best-effort.** It uses Reddit's public JSON endpoints with no OAuth. Reddit increasingly throttles or `403`-blocks unauthenticated traffic — especially from cloud/datacenter IPs — so it's mainly for quick local testing. For anything reliable (and for any hosted deployment), use OAuth below.

### With OAuth (recommended — the reliable path)

Reddit's Data API requires OAuth; the free tier is for **non-commercial** use (100 queries/min per app, averaged over a 10-minute window).

1. Create a Reddit app at <https://www.reddit.com/prefs/apps> (select **script** type) — this issues a client ID and secret.
2. Sign up for non-commercial Data API access via Reddit's [request form](https://support.reddithelp.com/hc/en-us/articles/14945211791892-Developer-Platform-Accessing-Reddit-Data) — Reddit policy now requires requesting access before use (usually quick for personal projects).
3. Export the credentials:

```bash
export REDDIT_CLIENT_ID=your_client_id
export REDDIT_CLIENT_SECRET=your_client_secret
reddit-mcp-go
```

### With write operations enabled

```bash
export REDDIT_CLIENT_ID=your_client_id
export REDDIT_CLIENT_SECRET=your_client_secret
export REDDIT_USERNAME=your_username
export REDDIT_PASSWORD=your_password
reddit-mcp-go
```

Safe mode (`standard`) is already on by default — 2-second write delays and duplicate detection protect your account from Reddit's spam filters.

## Installation

### go install

```bash
go install github.com/ngoldo/reddit-mcp-go/cmd/reddit-mcp-go@latest
```

### Prebuilt binaries

Download a binary for Linux, macOS, or Windows (amd64/arm64) from the [GitHub releases](https://github.com/ngoldo/reddit-mcp-go/releases) page (built with GoReleaser, checksums included).

### Docker

```bash
docker build -t reddit-mcp-go .

docker run -d \
  --name reddit-mcp-go \
  -p 3000:3000 \
  -e REDDIT_CLIENT_ID=your_client_id \
  -e REDDIT_CLIENT_SECRET=your_client_secret \
  reddit-mcp-go
```

The image defaults to HTTP transport (`TRANSPORT_TYPE=httpStream`, `PORT=3000`, `HOST=0.0.0.0`); the MCP endpoint is `http://localhost:3000/mcp`.

## Client Configuration

### Claude Desktop / any MCP config file

```json
{
  "mcpServers": {
    "reddit": {
      "command": "reddit-mcp-go",
      "env": {
        "REDDIT_CLIENT_ID": "your_client_id",
        "REDDIT_CLIENT_SECRET": "your_client_secret",
        "REDDIT_USERNAME": "your_username",
        "REDDIT_PASSWORD": "your_password",
        "REDDIT_SAFE_MODE": "standard"
      }
    }
  }
}
```

Use the absolute binary path (e.g. `~/go/bin/reddit-mcp-go`) if `reddit-mcp-go` is not on the PATH Claude Desktop sees.

Read-only with zero credentials:

```json
{
  "mcpServers": {
    "reddit": {
      "command": "reddit-mcp-go",
      "env": { "REDDIT_AUTH_MODE": "anonymous" }
    }
  }
}
```

### Claude Code

```bash
claude mcp add --transport stdio reddit \
  -e REDDIT_CLIENT_ID=your_client_id \
  -e REDDIT_CLIENT_SECRET=your_client_secret \
  -- reddit-mcp-go
```

Or anonymous: `claude mcp add --transport stdio reddit -e REDDIT_AUTH_MODE=anonymous -- reddit-mcp-go`

## Configuration Reference

A `.env` file in the working directory is loaded at startup (never overrides already-set variables).

| Variable                | Required | Default        | Description                                                                                     |
| ----------------------- | -------- | -------------- | ----------------------------------------------------------------------------------------------- |
| `REDDIT_CLIENT_ID`      | No\*     | —              | Reddit app client ID                                                                            |
| `REDDIT_CLIENT_SECRET`  | No\*     | —              | Reddit app client secret                                                                        |
| `REDDIT_USERNAME`       | No       | —              | Reddit username (for write operations; password OAuth grant)                                    |
| `REDDIT_PASSWORD`       | No       | —              | Reddit password (for write operations)                                                          |
| `REDDIT_USER_AGENT`     | No       | Auto-generated | Custom User-Agent; auto-generated as `go:reddit-mcp-go:<version> (by /u/<username\|anonymous>)` |
| `REDDIT_AUTH_MODE`      | No       | `auto`         | `auto`, `authenticated`, `anonymous` (invalid values exit at startup)                           |
| `REDDIT_SAFE_MODE`      | No       | **`standard`** | Write safeguards: `off`, `standard`, `strict` — **on by default**                               |
| `REDDIT_BOT_DISCLOSURE` | No       | `off`          | `auto` appends a bot footer to self posts, replies, and edits                                   |
| `REDDIT_BOT_FOOTER`     | No       | Built-in       | Custom footer text (only used when disclosure is `auto`)                                        |
| `REDDIT_CACHE`          | No       | `on`           | In-memory response cache; disabled on `off`, `false`, or `0`                                    |
| `REDDIT_CACHE_MAX_MB`   | No       | `50`           | Cache byte budget in MB (LRU eviction beyond this; non-positive/invalid falls back to 50)       |
| `TRANSPORT_TYPE`        | No       | stdio          | `httpStream` or `http` selects Streamable HTTP; anything else (including unset) is stdio        |
| `PORT`                  | No       | `3000`         | HTTP listen port                                                                                |
| `HOST`                  | No       | `127.0.0.1`    | HTTP listen host (the Docker image sets `0.0.0.0`)                                              |
| `OAUTH_ENABLED`         | No       | unset          | Exactly `true` enables bearer-token protection on `/mcp` and `/sse` (HTTP transport)            |
| `OAUTH_TOKEN`           | No       | Auto-generated | Bearer token; if unset, a random 64-hex-char token is generated and logged to stderr            |

\* Required only in `authenticated` mode — and for write operations in any mode.

### Authentication modes

| Mode             | Rate limit                              | Setup required | Best for                          |
| ---------------- | --------------------------------------- | -------------- | --------------------------------- |
| `anonymous`      | best-effort; often `403` from cloud IPs | None           | Quick local testing, read-only    |
| `auto` (default) | 100/min with creds, else best-effort    | Optional       | Flexible usage                    |
| `authenticated`  | 100 req/min (free non-commercial)       | App + sign-up  | Production / any cloud deployment |

In `auto` mode the server uses OAuth when both `REDDIT_CLIENT_ID` and `REDDIT_CLIENT_SECRET` are set, and degrades to the anonymous public JSON API otherwise. `authenticated` mode fails fast at startup if credentials are missing or invalid.

> **Reddit API access (as of 2026).** Registering an app at [prefs/apps](https://www.reddit.com/prefs/apps) still issues a client ID/secret, and the free **non-commercial** tier is 100 queries/min per OAuth client. Reddit policy now also requires [requesting Data API access](https://support.reddithelp.com/hc/en-us/articles/14945211791892-Developer-Platform-Accessing-Reddit-Data) before use, and OAuth is mandatory — unauthenticated Data API traffic is blocked. These terms change often; verify the current [Data API Wiki](https://support.reddithelp.com/hc/en-us/articles/16160319875092-Reddit-Data-API-Wiki) and [Responsible Builder Policy](https://support.reddithelp.com/hc/en-us/articles/42728983564564-Responsible-Builder-Policy). Commercial use requires a separate contract/paid tier.

### Safe mode (spam protection) — default `standard`

| Mode       | Write delay | Duplicate detection       | Use case                   |
| ---------- | ----------- | ------------------------- | -------------------------- |
| `off`      | None        | No                        | Explicit opt-out only      |
| `standard` | 2 seconds   | Last 10 items + cross-sub | **Default**, recommended   |
| `strict`   | 5 seconds   | Last 20 items + cross-sub | Cautious automated posting |

Safe mode enforces minimum delays between write operations, blocks duplicate content, and detects identical content posted across multiple subreddits (prohibited by Reddit's Responsible Builder Policy). Deletes are exempt. To opt out: `REDDIT_SAFE_MODE=off`.

### Bot disclosure

```bash
export REDDIT_BOT_DISCLOSURE=auto
```

Appends a footer to self posts, replies, and edits:

```text
---
🤖 I am a bot | Built with reddit-mcp-go
```

Customize with `REDDIT_BOT_FOOTER`. The footer is never stacked — if the content already ends with it, it is not appended again.

### Response cache

Read-only GET requests are cached in memory to relieve Reddit's tight rate limits. Volatile listings (hot/new/rising) and comment threads cache for 60 s; top/controversial, search, and `about` pages for 300 s; everything else 120 s. Total size is capped at `REDDIT_CACHE_MAX_MB` with LRU eviction; write operations and auth requests are never cached. Disable with `REDDIT_CACHE=off`.

## Transports

### stdio (default)

Running the binary with no `TRANSPORT_TYPE` (or any value other than `httpStream`/`http`) serves a single MCP session over stdin/stdout — this is what Claude Desktop and Claude Code use. All diagnostics go to stderr; stdout is reserved for the protocol.

### HTTP (`TRANSPORT_TYPE=httpStream`)

```bash
TRANSPORT_TYPE=httpStream PORT=3000 reddit-mcp-go
```

- **`/mcp`** — Streamable HTTP endpoint (modern MCP clients)
- **`/sse`** — legacy SSE endpoint for pre-2025-03-26 clients

### Bearer-token gate (HTTP only)

```bash
export OAUTH_ENABLED=true
export OAUTH_TOKEN=your-secret-token   # optional; auto-generated and logged if unset
TRANSPORT_TYPE=httpStream reddit-mcp-go
```

When enabled, both `/mcp` and `/sse` require `Authorization: Bearer <token>`. Missing/malformed header → `401` with body `Missing or invalid Authorization header`; wrong token → `403` with body `Invalid token`. The `401`/`403` messages appear in the response body, and no `WWW-Authenticate` header is sent. Comparison is constant-time (SHA-256 then constant-time equality).

```bash
curl -H "Authorization: Bearer $OAUTH_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}' \
     http://localhost:3000/mcp
```

## Behavior notes

### Robustness features

1. **Thing-ID normalization.** Comment ops (`delete_comment`, `edit_comment`) accept bare or `t1_`-prefixed IDs and return a clear error if you pass a `t3_` post ID; post ops accept bare or prefixed IDs and never double-prefix; `get_reddit_post` / `get_post_comments` strip a leading `t3_` instead of failing.
2. **`search_reddit` with `type=sr` / `type=user`.** Subreddit (`t5`) and user (`t2`) results are parsed and rendered with name, subscribers/karma, and link. `type=link` searches return posts.
3. **Safe-mode duplicate tracking records on success only.** A failed write does not poison the duplicate-detection window — retrying after a transient error won't be rejected as a duplicate of itself.
4. **Bot disclosure footer never stacks.** If the content already ends with the footer (e.g. when editing a previously footered post), it is not appended again.
5. **Clear error when app credentials are missing for writes.** Write ops with user credentials but no app credentials produce a clear message up front rather than an opaque HTTP error.
6. **Empty-string subreddit means home feed everywhere.** Passing `subreddit: ""` is treated as the home feed and labeled `home feed`.
7. **Token refresh safety margin.** OAuth tokens are refreshed within 30 seconds of expiry to avoid races against the exact expiry instant.
8. **Forgiving `REDDIT_CACHE` disabling.** `off`, `false`, and `0` all disable the cache.
9. **No Infinity/NaN in analysis output.** Subreddits with zero subscribers skip ratio-based health/engagement labels instead of dividing by zero.
10. **Clean output formatting.** Empty analysis sections omit the dangling `-` bullet, and stray leading/trailing template spaces are cleaned up.

### Additional behaviors

- **`REDDIT_SAFE_MODE` defaults to `standard`** — the safer default.
- **Deterministic timestamps.** Output never depends on the host locale or timezone. Header/metadata timestamps render as `YYYY-MM-DD HH:MM:SS UTC`; the four list timestamps render in a fixed en-US format in UTC (`1/2/2006, 3:04:05 PM`). Numbers use en-US comma grouping.
- **Truncation counts Unicode runes** rather than UTF-16 code units.
- **Bearer gate wording is in the body.** The `401`/`403` messages appear in the response body, and no `WWW-Authenticate` header is sent.
- **User-Agent** is auto-generated as `go:reddit-mcp-go:<version> (by /u/<username|anonymous>)`; a custom `REDDIT_USER_AGENT` is used verbatim with a non-fatal stderr warning if it doesn't match Reddit's recommended format.
- Other behaviors: cache TTL rules and LRU semantics, OAuth flows with single 401-retry, the synthetic `reply_to_post` response (score=1, client-clock timestamp, no refetch), the `create_post` post-submit refetch, comment flattening with no `more`-node expansion and depth display capped at 3, all engagement-heuristic thresholds and label strings, and handler error message text (including the doubled `Failed to X: Failed to X for Y: HTTP 404` pattern).

## Reddit Responsible Builder Policy

This server is designed with [Reddit's Responsible Builder Policy](https://support.reddithelp.com/hc/en-us/articles/42728983564564-Responsible-Builder-Policy) in mind:

- **Safe mode on by default** — rate limiting and duplicate detection prevent spam
- **Cross-subreddit duplicate detection** — blocks identical content across subreddits
- **Bot disclosure support** — optional automated footer for transparency
- **No voting/karma manipulation** — upvote/downvote tools are intentionally excluded
- **No private messaging** — DM tools are intentionally excluded
- **Policy-aware AI instructions** — server instructions remind AI assistants of data usage restrictions

## Development

```bash
make build      # Build with version from git describe (bin/reddit-mcp-go)
make test       # go test ./...
make vet        # go vet ./...
make fmt        # gofmt -w .
make fmt-check  # Fail if any file needs gofmt
make lint       # golangci-lint if installed, else go vet
```

CLI flags: `reddit-mcp-go --version` / `--help`.

## Credits

Tool design and behavior were informed by [`reddit-mcp-server`](https://github.com/jordanburke/reddit-mcp-server) by [jordanburke](https://github.com/jordanburke) — the original TypeScript/FastMCP project that served as the reference for this independent Go implementation. Thanks for the original work.

## License

[Apache 2.0](LICENSE)
