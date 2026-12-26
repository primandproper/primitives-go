package filtering

// ArchiveDecision is whether the caller a filter is being decoded for may see
// archived rows. Every converter from a wire format needs one before it will
// hand a filter back: FromParams and ExtractQueryFilterFromRequest here, and
// QueryFilterFromProto in filtering/grpc.
//
// It is a struct rather than a bool so that a call site reads as a decision —
// ExtractQueryFilterFromRequest(req, ArchivedDenied) — and so that a bare true
// does not compile in its place. Its zero value is ArchivedDenied: a decision
// nobody made is the one that leaks nothing.
//
// # Why the archive decision is an argument
//
// A client's request for archived rows is a request, not an instruction.
// Whether a caller may see them is a question only the surface can answer, and
// when answering it was something each surface did to the filter afterward, the
// surfaces that forgot handed archived rows to anybody holding the read grant —
// the archive grant became a name rather than a policy, and nothing failed to
// say so. As an argument, no surface can decode a filter without making the
// decision.
type ArchiveDecision struct {
	allowed bool
}

var (
	// ArchivedAllowed honors a client's request for archived rows as sent. Pass
	// it for a caller holding the grant that archives what the read pages, or
	// for a surface whose noun has no archive to hide.
	ArchivedAllowed = ArchiveDecision{allowed: true}

	// ArchivedDenied clears a client's request for archived rows, so the read
	// answers with live rows whatever the client asked for.
	ArchivedDenied = ArchiveDecision{}
)

// ArchivedIf is the decision a surface reaches by asking, as in
// ArchivedIf(grants.Has(PermissionArchiveWidgets)).
func ArchivedIf(allowed bool) ArchiveDecision {
	return ArchiveDecision{allowed: allowed}
}

// Allowed reports whether the decision honors a request for archived rows.
func (d ArchiveDecision) Allowed() bool {
	return d.allowed
}

// Apply holds a filter to the decision, reporting whether that took away a
// request for archived rows. The converters call it, so a surface using one of
// them does not; it is exported for a decoder of some other format, such as a
// JSON body or a tool call, for the same reason Normalize is.
//
// ArchivedAllowed leaves IncludeArchived as it was. ArchivedDenied clears it to
// absent rather than writing false, so the store receives the filter of a
// caller who never asked. That is a narrowing and not a refusal: a client that
// asked for archived rows it may not see is answered with live ones, unless the
// surface reads cleared and answers otherwise. An absent field stays absent
// either way.
//
// A denied false is dropped too, but is not reported: it asked for what an
// absent field asks for, and nothing changed.
func (d ArchiveDecision) Apply(qf *QueryFilter) (cleared bool) {
	if d.allowed || qf == nil || qf.IncludeArchived == nil {
		return false
	}

	cleared = *qf.IncludeArchived
	qf.IncludeArchived = nil

	return cleared
}
