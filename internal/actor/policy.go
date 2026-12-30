package actor

type (
	MailSend     string
	MailClose    string
	MailHook     string
	CleanupApply string
	GateBash     string
	PatrolAudit  string
)

const (
	MailSendNone                MailSend     = "none"
	MailSendAll                 MailSend     = "all"
	MailSendChildParentMeta     MailSend     = "child_parent_meta"
	MailSendParentPeers         MailSend     = "parent_peers"
	MailSendHandoffOnly         MailSend     = "handoff_only"
	MailCloseNone               MailClose    = "none"
	MailCloseOwnAsk             MailClose    = "own_ask"
	MailCloseOwnAskAndAddressed MailClose    = "own_ask_and_addressed_reply_note"
	MailHookNoop                MailHook     = "noop"
	MailHookMeta                MailHook     = "meta"
	MailHookRole                MailHook     = "role"
	MailHookWarnUnregistered    MailHook     = "warn_unregistered"
	CleanupDenied               CleanupApply = "denied"
	CleanupGlobal               CleanupApply = "global"
	CleanupOwnSubtree           CleanupApply = "own_subtree"
	CleanupExplicitAll          CleanupApply = "explicit_all_only"
	CleanupProtected            CleanupApply = "protected"
	GateStandard                GateBash     = "standard"
	GateMeta                    GateBash     = "meta"
	GateLead                    GateBash     = "lead"
	GateSubagentSafe            GateBash     = "subagent_safe"
	PatrolExcluded              PatrolAudit  = "excluded"
	PatrolResident              PatrolAudit  = "resident"
	PatrolTracked               PatrolAudit  = "tracked"
	PatrolUnregistered          PatrolAudit  = "unregistered"
)

type Capabilities struct {
	MailSend             MailSend
	MailClose            MailClose
	MailHook             MailHook
	MailNudge, MailSweep bool
	CleanupApply         CleanupApply
	GateBash             GateBash
	PatrolAudit          PatrolAudit
}

// CapabilitiesOf returns the fail-closed policy for a kind.
func CapabilitiesOf(k Kind) Capabilities {
	switch k {
	case KindMeta:
		return Capabilities{MailSendAll, MailCloseOwnAskAndAddressed, MailHookMeta, true, true, CleanupGlobal, GateMeta, PatrolResident}
	case KindLead:
		return Capabilities{MailSendChildParentMeta, MailCloseOwnAskAndAddressed, MailHookRole, true, true, CleanupOwnSubtree, GateLead, PatrolResident}
	case KindWorker:
		return Capabilities{MailSendParentPeers, MailCloseOwnAskAndAddressed, MailHookRole, true, true, CleanupDenied, GateStandard, PatrolTracked}
	case KindConsult:
		// Follow-up wiring can adjust KindConsult in this single entry.
		return Capabilities{MailSendHandoffOnly, MailCloseOwnAsk, MailHookNoop, false, false, CleanupProtected, GateStandard, PatrolExcluded}
	case KindSubagent:
		return Capabilities{MailSendNone, MailCloseNone, MailHookNoop, false, false, CleanupDenied, GateSubagentSafe, PatrolExcluded}
	case KindUntracked:
		return Capabilities{MailSendNone, MailCloseNone, MailHookWarnUnregistered, false, false, CleanupExplicitAll, GateStandard, PatrolUnregistered}
	case KindExternalCLI:
		return Capabilities{MailSendNone, MailCloseNone, MailHookNoop, false, false, CleanupGlobal, GateStandard, PatrolExcluded}
	default:
		return Capabilities{}
	}
}
