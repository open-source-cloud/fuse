package packages

import (
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/telegram"
)

// isTelegramFunction reports whether fullID belongs to the telegram package. Every telegram
// function takes the bot token as input, which a model would have to produce and the LLM
// provider would see, so none of them is an agent tool. Workflows use them as nodes.
func isTelegramFunction(fullID string) bool {
	return strings.HasPrefix(fullID, telegram.PackageID+"/")
}
