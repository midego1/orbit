package app

import (
	"context"

	"github.com/coollabsio/orbit/server/internal/assistant"
	"github.com/coollabsio/orbit/server/internal/mcp"
	"github.com/coollabsio/orbit/server/internal/platform/config"
	"github.com/coollabsio/orbit/server/internal/platform/jobs"
	"github.com/coollabsio/orbit/server/internal/tokenapi"
)

// Ask AI (internal/assistant): the in-app assistant, acting as the signed-in member through the MCP tools.
func init() {
	register(func(m *Mount) error {
		tools := mcp.NewTools(mcp.NewCalls(tokenapi.New(m.DB, m.Config.HTTP.PublicOrigin).WithUploads(m.Uploads)))
		options := assistant.OptionsFromConfig((*[32]byte)(m.Config.AppKey), m.Config.AI,
			m.Config.Environment == config.EnvironmentDevelopment)
		service := assistant.NewService(m.DB, m.Auth, tools, options)
		assistant.Register(m.Router, service)
		// assistant.purge deletes conversations past their 30 days (their transcripts hold workspace content), a batch per
		// transaction; a lock timeout or any other error is retried on the next run.
		return m.Job(maintenanceKind(assistantPurge), func(ctx context.Context, _ jobs.JobContext) error {
			if _, err := service.PurgeConversations(ctx); err != nil {
				return jobs.Retryable("purging Ask AI conversations failed: " + err.Error())
			}
			return nil
		})
	})
}
