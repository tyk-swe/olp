package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/agents/publications"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/gateway/surface/playground"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/routing"
)

type playgroundToolRuntime struct {
	pool    *pgxpool.Pool
	servers *registration.Server
}

func newPlaygroundToolRuntime(pool *pgxpool.Pool, servers *registration.Server) playground.ToolRuntime {
	if pool == nil || servers == nil {
		return nil
	}
	return &playgroundToolRuntime{pool: pool, servers: servers}
}

func (r *playgroundToolRuntime) ResolveTools(ctx context.Context, caller playground.Caller, serverIDs, toolsetIDs []string, mode string) ([]playground.ResolvedTool, error) {
	action := authz.View
	if mode == playground.ToolModeLive {
		action = authz.Change
	}

	serverCache := make(map[string]*registration.Definition, len(serverIDs)+len(toolsetIDs))
	loadServer := func(id string) (*registration.Definition, error) {
		if cached, ok := serverCache[id]; ok {
			return cached, nil
		}
		saved, err := registration.Load(ctx, r.pool, id, false)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, problem.Fail(http.StatusNotFound, "mcp_server_not_found", "The requested MCP server was not found.")
			}
			return nil, err
		}
		if caller.AuthorizeProject != nil {
			if err := caller.AuthorizeProject(&saved.ProjectID, action); err != nil {
				return nil, err
			}
		}
		if saved.RetiredAt != nil {
			return nil, problem.Fail(http.StatusConflict, "mcp_server_retired", "Retired MCP servers cannot be used in Playground.")
		}
		if !saved.Enabled {
			return nil, problem.Fail(http.StatusConflict, "mcp_server_disabled", "Enable this MCP server before using it in Playground.")
		}
		if saved.Catalog == nil {
			return nil, problem.Fail(http.StatusConflict, "mcp_catalog_missing", "Certify this MCP server's tool catalog before using it in Playground.")
		}
		serverCache[id] = saved
		return saved, nil
	}

	resolved := make([]playground.ResolvedTool, 0)
	for _, serverID := range serverIDs {
		saved, err := loadServer(serverID)
		if err != nil {
			return nil, err
		}
		for _, t := range saved.Catalog.Tools {
			resolved = append(resolved, playground.ResolvedTool{
				Name:              t.Name,
				UpstreamName:      t.Name,
				Description:       t.Description,
				InputSchema:       t.InputSchema,
				SourceType:        "mcp_server",
				SourceID:          saved.ID,
				SourceName:        saved.Name,
				ServerID:          saved.ID,
				ServerName:        saved.Name,
				ProjectID:         saved.ProjectID,
				Classification:    "",
				RequiresUserGrant: saved.OAuth != nil || saved.Delegation != nil,
				Server:            saved,
			})
		}
	}

	for _, toolsetID := range toolsetIDs {
		pub, err := publications.Load(ctx, r.pool, toolsetID, "toolset", false)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, problem.Fail(http.StatusNotFound, "toolset_not_found", "The requested toolset was not found.")
			}
			return nil, err
		}
		if caller.AuthorizeProject != nil {
			if err := caller.AuthorizeProject(&pub.ProjectID, action); err != nil {
				return nil, err
			}
		}
		if pub.Retired {
			return nil, problem.Fail(http.StatusConflict, "toolset_retired", "Retired toolsets cannot be used in Playground.")
		}
		if pub.RevisionID == nil {
			return nil, problem.Fail(http.StatusConflict, "toolset_unpublished", "Publish this toolset before using it in Playground.")
		}
		rev, err := publications.LoadRevision(ctx, r.pool, pub.ID, *pub.RevisionID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, problem.Fail(http.StatusConflict, "toolset_unpublished", "The published toolset revision could not be loaded.")
			}
			return nil, err
		}
		if rev.Definition.Toolset == nil {
			return nil, problem.Fail(http.StatusConflict, "toolset_invalid", "The published toolset revision does not define any tools.")
		}
		for _, pin := range rev.Definition.Toolset.Tools {
			saved, err := loadServer(pin.ServerID)
			if err != nil {
				return nil, err
			}
			if saved.ProjectID != pub.ProjectID || saved.RevisionID != pin.RevisionID || saved.Catalog.Digest != pin.CatalogDigest {
				return nil, problem.Fail(http.StatusConflict, "mcp_tool_drifted", "A tool in this toolset has drifted from its pinned MCP server revision. Republish the toolset first.")
			}
			var certified *routing.MCPTool
			for i := range saved.Catalog.Tools {
				if saved.Catalog.Tools[i].Name == pin.Name {
					certified = &saved.Catalog.Tools[i]
					break
				}
			}
			if certified == nil {
				return nil, problem.Fail(http.StatusConflict, "mcp_tool_drifted", "A pinned tool is no longer present in its MCP server catalog.")
			}
			resolved = append(resolved, playground.ResolvedTool{
				Name:              pin.Alias,
				UpstreamName:      pin.Name,
				Description:       certified.Description,
				InputSchema:       certified.InputSchema,
				SourceType:        "toolset",
				SourceID:          pub.ID,
				SourceName:        pub.Name,
				ServerID:          saved.ID,
				ServerName:        saved.Name,
				ProjectID:         saved.ProjectID,
				Classification:    pin.Classification,
				RequiresUserGrant: saved.OAuth != nil || saved.Delegation != nil,
				Server:            saved,
			})
		}
	}
	return resolved, nil
}

func (r *playgroundToolRuntime) ExecuteTool(ctx context.Context, tool playground.ResolvedTool, args json.RawMessage) (playground.ToolCallOutcome, error) {
	if tool.Server == nil {
		return playground.ToolCallOutcome{}, problem.Fail(http.StatusInternalServerError, "mcp_server_missing", "MCP server definition is unavailable for execution.")
	}
	res, err := r.servers.ExecuteCertifiedTool(ctx, tool.Server, tool.UpstreamName, args, playground.ToolModeLive)
	if err != nil {
		return playground.ToolCallOutcome{}, err
	}
	return playground.ToolCallOutcome{
		Valid:             res.Valid,
		ValidationErrors:  res.ValidationErrors,
		Executed:          res.Executed,
		Status:            res.Status,
		LatencyMS:         res.LatencyMS,
		IsError:           res.IsError,
		Content:           res.Content,
		StructuredContent: res.StructuredContent,
		ErrorCode:         res.ErrorCode,
		ErrorMessage:      res.ErrorMessage,
	}, nil
}
