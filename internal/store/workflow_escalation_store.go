package store

import "fmt"

func (t *Tx) SendWorkflowEscalationNote(role, parent, head string) (bool, error) {
	if head == "" {
		head = "unresolved"
	}
	body := fmt.Sprintf("Workflow for %s at HEAD %s reached its rework limit; parent direction is needed.", role, head)
	var exists bool
	if err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE sender=? AND recipient=? AND kind='note' AND body=?)`, role, parent, body).Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}
	_, err := t.Send(Message{From: role, To: parent, Kind: KindNote, Body: body, Wakes: true}, "workflow")
	return err == nil, err
}
