package packages

import "github.com/open-source-cloud/fuse/internal/packages/functions/email"

// isEmailSendFunction reports whether fullID is email/send. It takes the SMTP password or the
// provider API key as input, and the host to send them to, so it is not an agent tool.
// email/parse stays available.
func isEmailSendFunction(fullID string) bool {
	return fullID == email.PackageID+"/"+email.SendFunctionID
}
