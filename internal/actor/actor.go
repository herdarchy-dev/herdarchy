package actor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const ConsultToken = "herdarchy-consult"

type Kind uint8

const (
	KindExternalCLI Kind = iota
	KindSubagent
	KindMeta
	KindLead
	KindWorker
	KindConsult
	KindUntracked
	kindCount
)

func AllKinds() []Kind {
	return []Kind{KindExternalCLI, KindSubagent, KindMeta, KindLead, KindWorker, KindConsult, KindUntracked}
}

func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return "unknown"
}

var kindNames = [...]string{"external_cli", "subagent", "meta", "lead", "worker", "consult", "untracked"}

type Actor struct {
	Kind                    Kind
	Role, PaneID, SessionID string
	Record                  *store.RoleRecord
	StalePane               bool
}

func ConsultRoleName(paneID string) string {
	sum := sha256.Sum256([]byte(paneID))
	return "consult-" + hex.EncodeToString(sum[:4])
}

var ErrSessionCollision = errors.New("caller agent session collides with another active role")
