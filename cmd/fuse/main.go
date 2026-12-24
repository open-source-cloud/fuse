// FUSE Workflow Engine application server
//
// @title FUSE Workflow Engine API
// @version 1.0
// @description Actor-based workflow engine for end-to-end automations and task pipelines
// @contact.name FUSE Team
// @license.name GitHub Repository
// @license.url https://github.com/open-source-cloud/fuse
// @host localhost:9090
// @BasePath /
//
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description API key as "Bearer fuse_<id>_<secret>". Required on /v1 routes (except webhooks) when API_AUTH_ENABLED=true.
package main

import (
	// Time zones of cron triggers, for hosts without a zone database.
	_ "time/tzdata"

	"github.com/open-source-cloud/fuse/internal/app/cli"
)

// FUSE Workflow Engine application cli entrypoint
func main() {
	cli.Run()
}
