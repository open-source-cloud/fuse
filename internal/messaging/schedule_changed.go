package messaging

// NewScheduleChangedMessage tells the cron scheduler that a schedule was paused, resumed or got a
// backfill, so it acts now and not at its next check.
func NewScheduleChangedMessage() Message {
	return Message{Type: ScheduleChanged}
}
