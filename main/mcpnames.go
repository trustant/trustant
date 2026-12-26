// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package main

// mcpnames.go names the tools of /mcp (spec/379-cloud-disable.md). On the user's
// machine every tool starts with desktop_, so that an agent connected to the
// cloud Trustant too, which has the same tools, can tell them apart. In hosted
// mode (the cloud) the names have no prefix. The code registers and handles the
// plain names: the prefix is added and removed here.

import (
	"context"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	mcpDesktopPrefix = "desktop_"
	// mcpToolPrefixMark is in the scripts of the views, which call the tools.
	mcpToolPrefixMark = "__TRUSTANT_TOOL_PREFIX__"
)

func mcpToolPrefix() string {
	if hosted.Enabled {
		return ""
	}
	return mcpDesktopPrefix
}

// mcpToolMention finds the tools named in the texts for the agent.
var mcpToolMention = regexp.MustCompile(`<server>__<tool>|\b(?:` +
	`(?:openserverless|postgres|redis|s3|milvus|react)__[a-z0-9_]*|` +
	`apps_list|app_(?:select|create|status|save|show|publish|env|api|code|fetch)|publish_status|` +
	`files_(?:list|read|write|delete|search)|action_(?:deploy|list|invoke)|` +
	`db_(?:postgres|redis|milvus)|bucket_(?:web|data))\b`)

// mcpNamed puts the prefix on the tools named in text.
func mcpNamed(text string) string {
	prefix := mcpToolPrefix()
	if prefix == "" {
		return text
	}
	return mcpToolMention.ReplaceAllStringFunc(text, func(name string) string { return prefix + name })
}

// withToolPrefix gives a view's script the prefix of the tools it calls.
func withToolPrefix(script string) string {
	return strings.ReplaceAll(script, mcpToolPrefixMark, mcpToolPrefix())
}

// mcpNamesMiddleware lists the tools with their prefix and takes it off a call.
// A call with the plain name works too.
func mcpNamesMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		prefix := mcpToolPrefix()
		if prefix == "" {
			return next(ctx, method, req)
		}
		if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil {
			call.Params.Name = strings.TrimPrefix(call.Params.Name, prefix)
		}
		res, err := next(ctx, method, req)
		if list, ok := res.(*mcp.ListToolsResult); ok && err == nil {
			named := *list
			named.Tools = make([]*mcp.Tool, len(list.Tools))
			for i, t := range list.Tools {
				c := *t // the server keeps the original
				c.Name, c.Description = prefix+t.Name, mcpNamed(t.Description)
				named.Tools[i] = &c
			}
			return &named, nil
		}
		return res, err
	}
}
