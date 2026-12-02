package policy

// This file ports server/policies/template.ts and the team's template
// abilities. Templates share the documents table, so a template is a
// Document without memberships (LoadTemplates).

// TemplateActions are the abilities on a template, in the order Outline
// registers them.
var TemplateActions = []string{"read", "listRevisions", "update", "move", "duplicate", "delete", "restore"}

// templateKey keeps a template's abilities apart from the document
// abilities of the same record in an evaluator.
type templateKey struct{ d *Document }

// TemplatePolicies serializes the policies of several templates.
func TemplatePolicies(a *Actor, ts []*Document) []Policy {
	ev := newEvaluator(a)
	out := make([]Policy, len(ts))
	for i, t := range ts {
		p := Policy{ID: t.Id, Abilities: make(map[string]Ability, len(TemplateActions))}
		for _, action := range TemplateActions {
			p.Abilities[action] = ev.template(action, t)
		}
		out[i] = p
	}
	return out
}

// CanTemplate reports whether the actor may take the action on t.
func CanTemplate(a *Actor, action string, t *Document) bool {
	return Allowed(newEvaluator(a).template(action, t))
}

// CanCreateTemplate is "createTemplate" (and "updateTemplate") on the
// actor's team: workspace templates are for admins.
func CanCreateTemplate(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() }

func (ev *evaluator) template(action string, t *Document) Ability {
	if t == nil {
		return false
	}
	return ev.remember(templateKey{t}, action, func() any { return ev.templateCondition(action, t) })
}

func (ev *evaluator) templateCondition(action string, t *Document) any {
	a := ev.a
	can := func(action string) Ability { return ev.template(action, t) }
	workspace := t.GetString("outlineCollectionId") == ""
	manage := func() any {
		return or(and(workspace, CanCreateTemplate(a)), ev.collection("manageTemplate", t.Collection))
	}

	switch action {
	case "read":
		return and(a.inTeam(t.Record),
			or(!t.IsDraft(), t.GetString("createdById") == a.ID()),
			or(
				and(workspace, a.isTeam(a.Team)),
				ev.collection("readDocument", t.Collection),
			),
		)

	case "listRevisions":
		return or(and(can("read"), !a.IsGuest()), and(can("update"), a.IsGuest()))

	case "update", "move", "duplicate":
		return and(can("read"), manage())

	case "delete":
		return and(can("update"), !t.IsDeleted())

	case "restore":
		return and(t.IsDeleted(), a.inTeam(t.Record), manage())
	}
	return false
}
