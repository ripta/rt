package approve

// RuleWarnings reports the warnings that involve one rule of a layer and section.
//
// It reads the rule as it sits in the merged ruleset. That covers the findings about the rule alone,
// the inert finding of an allow rule, and the coverage findings that pair it with another rule.
//
// The rule is found by its kind and payload. The call works after an add reports added, replaced,
// or unchanged.
//
// It returns nil for a layer that is not a file, and for a rule the store does not hold.
func (s *Store) RuleWarnings(layer string, section Section, rule Rule) []Warning {
	if layer != GlobalLayerLabel && layer != ProjectLayerLabel {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	t := s.target(layer)
	rs := s.mergedRules()

	var entries []*Rule
	rules := mergedSection(rs, section)
	for i := range rules {
		if rules[i].layer == t.kind && payloadEqual(&rules[i], &rule) {
			entries = append(entries, &rules[i])
		}
	}

	var out []Warning

	for _, entry := range entries {
		out = append(out, ruleWarnings(string(section), []Rule{*entry})...)

		if section == SectionAllow {
			out = append(out, inertWarnings([]Rule{*entry}, t.layer.Path+": ")...)
		}

		out = append(out, coverageWarningsFor(rs, section, entry)...)
	}

	return out
}

func mergedSection(rs *Ruleset, section Section) []Rule {
	switch section {
	case SectionDeny:
		return rs.Deny
	case SectionRestrict:
		return rs.Restrict
	}

	return rs.Allow
}

// coverageWarningsFor reports the coverage findings in which entry takes part, as the wrapper rule or
// as the prefix rule that covers one.
func coverageWarningsFor(rs *Ruleset, section Section, entry *Rule) []Warning {
	var out []Warning

	switch {
	case section == SectionAllow && entry.kind == KindWrapper:
		for i := range rs.Allow {
			if w, ok := coveredByAllowWarning(&rs.Allow[i], entry); ok {
				out = append(out, w)
			}
		}

		for i := range rs.Deny {
			if w, ok := deadByDenyWarning(&rs.Deny[i], entry); ok {
				out = append(out, w)
			}
		}
	case section == SectionAllow && entry.kind == KindPrefix:
		for i := range rs.Allow {
			if rs.Allow[i].kind != KindWrapper {
				continue
			}
			if w, ok := coveredByAllowWarning(entry, &rs.Allow[i]); ok {
				out = append(out, w)
			}
		}
	case section == SectionDeny && entry.kind == KindPrefix:
		for i := range rs.Allow {
			if rs.Allow[i].kind != KindWrapper {
				continue
			}
			if w, ok := deadByDenyWarning(entry, &rs.Allow[i]); ok {
				out = append(out, w)
			}
		}
	}

	return out
}
