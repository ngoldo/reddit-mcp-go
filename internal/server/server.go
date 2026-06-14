// Package server wires the Reddit client into a Model Context Protocol
// server using github.com/modelcontextprotocol/go-sdk v1.6.1.
//
// Spec contract: .spec/tools.md (all 17 tools, schemas, descriptions, and
// output templates are verbatim) and .spec/gosdk.md (verified SDK API).
//
// DESIGN DECISIONS (places where the Go SDK forced a concrete choice —
// implementers must not silently revisit these):
//
//  1. EXPLICIT SCHEMAS FOR EVERY TOOL. jsonschema-go struct tags carry
//     descriptions only (no enum=/default=/min= syntax in v0.4.3), so every
//     tool sets Tool.InputSchema to a hand-written *jsonschema.Schema
//     carrying the verbatim descriptions, enums, defaults, and min/max from
//     .spec/tools.md. The jsonschema struct tags on the input structs
//     duplicate the descriptions as in-code documentation ONLY — when an
//     explicit InputSchema is set the SDK ignores struct tags entirely, so
//     the hand-written schema is authoritative.
//
//  2. DEFAULTS ARE APPLIED BY THE SDK. mcp/tool.go applySchema runs
//     Resolved.ApplyDefaults before validation and unmarshaling (verified in
//     .spec/gosdk.md §2), so handlers receive the schema defaults for
//     omitted optional properties. Handlers must NOT re-default schema-backed
//     fields. (Defaults are honored only on non-required properties — all of
//     ours are optional.)
//
//  3. NUMERIC PARAMS ARE JSON "number" WITH float64 GO FIELDS. The limit
//     params use JSON type "number" (not "integer"), and the Go fields are
//     float64 to survive fractional inputs; implementers convert with
//     int(args.Limit) at the call site.
//
//  4. PLAIN-TEXT OUTPUT ONLY. Every handler is ToolHandlerFor[In, any]
//     (Out = any → no output schema, no structured content), returning a
//     single TextContent.
//
//  5. ERROR SURFACE. Handlers return a plain error; the SDK converts it to
//     an IsError tool result whose text is the raw error string, with no
//     outer wrapper prefix added (the handler-level "Failed to <action>: …"
//     messages from the specs are returned verbatim). This is the resolution
//     to .spec/tools.md §1.3's open question.
//
//  6. SERVER IDENTITY. Name "reddit-mcp-go", Title "Reddit MCP Server",
//     Version = build-injected main.Version via cfg.Version. Instructions are
//     the verbatim §1.2 string.
//
//  7. EMPTY-PARAM TOOLS (test_connection, get_trending_subreddits)
//     get an explicit empty-object schema ({"type":"object"}) — open so that
//     unknown keys are stripped, unlike the SDK's closed inferred struct
//     schemas.
package server

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ngoldo/reddit-mcp-go/internal/config"
	"github.com/ngoldo/reddit-mcp-go/internal/reddit"
)

// ServerName is the MCP server name (.spec/tools.md §1.1).
const ServerName = "reddit-mcp-go"

// Instructions is the verbatim server-level instructions string
// (.spec/tools.md §1.2).
const Instructions = `A comprehensive Reddit MCP server that provides tools for interacting with Reddit API.

Available capabilities:
- Fetch Reddit posts, comments, and user information
- Get subreddit details and statistics
- Search Reddit content across posts and subreddits
- Create posts and reply to posts/comments (with authentication)
- Edit your own posts and comments (with authentication)
- Delete your own posts and comments (with authentication)
- Analyze engagement metrics and community insights

For write operations (posting, replying, editing, deleting), ensure REDDIT_USERNAME and REDDIT_PASSWORD are configured.

IMPORTANT - Reddit Responsible Builder Policy compliance:
- Data retrieved via these tools must NOT be used for AI model training without Reddit's written approval
- Data must NOT be sold, licensed, or commercially redistributed
- Do NOT attempt to de-anonymize or re-identify Reddit users
- Do NOT post identical or substantially similar content across multiple subreddits
- Do NOT use these tools to manipulate votes, karma, or circumvent Reddit safety mechanisms
- All bot-generated content must clearly disclose its automated nature
- Bots must NOT send private/direct messages without explicit user consent
For details: https://support.reddithelp.com/hc/en-us/articles/42728983564564-Responsible-Builder-Policy`

// ErrUserAuthRequired is the verbatim layer-1 write-gate message every write
// tool throws when REDDIT_USERNAME/REDDIT_PASSWORD are not configured
// (.spec/client.md §6). Handlers check cfg.WriteCredsConfigured.
const ErrUserAuthRequired = "User authentication required. Please set REDDIT_USERNAME and REDDIT_PASSWORD environment variables."

// handlers carries the tool handlers' shared dependencies. client may be nil
// (test_connection reports "Not initialized" then; every other tool
// must error with "Reddit client not initialized").
type handlers struct {
	cfg    *config.Config
	client *reddit.Client
}

// NewServer builds the MCP server and registers all 17 tools in their
// registration order. The caller owns transport selection (stdio vs
// Streamable HTTP) — see cmd/reddit-mcp-go.
func NewServer(cfg *config.Config, client *reddit.Client) *mcp.Server {
	srv := mcp.NewServer(
		&mcp.Implementation{
			Name:    ServerName,
			Title:   "Reddit MCP Server",
			Version: cfg.Version,
		},
		&mcp.ServerOptions{
			Instructions: Instructions,
		},
	)
	registerTools(srv, &handlers{cfg: cfg, client: client})
	return srv
}
