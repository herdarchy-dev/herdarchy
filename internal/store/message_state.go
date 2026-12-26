package store

const (
	// Unsettled messages include work waiting for a turn to process it.
	unsettledMessageStatesSQL = "'sent', 'delivered', 'waiting'"
	// Deliverable messages are already sent or have been shown.
	deliverableMessageStatesSQL = "'sent', 'delivered'"
)

func unsettledMessageStatePredicate(column string) string {
	return column + " IN (" + unsettledMessageStatesSQL + ")"
}

func deliverableMessageStatePredicate(column string) string {
	return column + " IN (" + deliverableMessageStatesSQL + ")"
}
