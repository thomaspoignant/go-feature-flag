package flagfile

import (
	"bytes"
	"errors"
	"slices"
)

const (
	fieldVariation   = "variation"
	fieldPercentage  = "percentage"
	fieldProgressive = "progressiveRollout"
	fieldFrom        = "from"
	fieldState       = "state"
)

var errShared = errors.New(
	"the rule is defined through a YAML anchor or a merge, write it in the flag to use a guardedRollout")

// editor changes the fields of one rule by splicing the text. The positions are computed again after each change.
type editor struct {
	text      []byte
	format    string
	flagKey   string
	ruleIndex int
}

// write puts the outcome in the rule.
func (e *editor) write(o outcome) error {
	steps := []func() error{
		func() error { return e.setVariation(o.variation) },
		func() error { return e.setProgressive(o) },
		func() error { return e.remove(fieldPercentage) },
		func() error { return e.setFrom(o.from) },
		func() error { return e.setState(o.stateFields()) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func (e *editor) setVariation(name string) error {
	rule, err := e.rule()
	if err != nil {
		return err
	}
	if current := rule.find(fieldVariation); current != nil {
		e.splice(rule.replaceString(current, name))
		return nil
	}
	// Next to the guardedRollout. A comment above it stays above it.
	i := max(rule.index(fieldGuarded)-1, 0)
	e.splice(rule.insertAfter(&rule.entries[i], pair{fieldVariation, name}))
	return nil
}

func (e *editor) setProgressive(o outcome) error {
	if !o.ramping() {
		return e.remove(fieldProgressive)
	}
	rule, err := e.rule()
	if err != nil {
		return err
	}
	if current := rule.find(fieldProgressive); current != nil {
		e.splice(rule.replace(current, o.progressive()))
		return nil
	}
	e.splice(rule.insertAfter(rule.find(fieldVariation), pair{fieldProgressive, o.progressive()}))
	return nil
}

// setFrom writes the default value of from, which would be lost once the variation of the rule changes.
func (e *editor) setFrom(from string) error {
	guarded, err := e.guarded()
	if err != nil {
		return err
	}
	if current := guarded.find(fieldFrom); current != nil {
		e.splice(guarded.replaceString(current, from))
		return nil
	}
	e.splice(guarded.insertAfter(&guarded.entries[0], pair{fieldFrom, from}))
	return nil
}

func (e *editor) setState(state pairs) error {
	guarded, err := e.guarded()
	if err != nil {
		return err
	}
	if current := guarded.find(fieldState); current != nil {
		e.splice(guarded.replace(current, state))
		return nil
	}
	e.splice(guarded.insertAfter(&guarded.entries[len(guarded.entries)-1], pair{fieldState, state}))
	return nil
}

func (e *editor) remove(name string) error {
	rule, err := e.rule()
	if err != nil {
		return err
	}
	if current := rule.find(name); current != nil {
		e.splice(rule.remove(current))
	}
	return nil
}

func (e *editor) splice(s splice) {
	e.text = slices.Concat(e.text[:s.start], []byte(s.text), e.text[s.end:])
}

func (e *editor) rule() (object, error) {
	if e.format == formatJSON {
		return e.jsonRule()
	}
	return e.yamlRule()
}

func (e *editor) guarded() (object, error) {
	rule, err := e.rule()
	if err != nil {
		return object{}, err
	}
	entry := rule.find(fieldGuarded)
	if entry == nil {
		return object{}, errShared
	}
	return rule.child(entry)
}

// splice replaces text[start:end].
type splice struct {
	start, end int
	text       string
}

func newline(text []byte) string {
	if i := bytes.IndexByte(text, '\n'); i > 0 && text[i-1] == '\r' {
		return "\r\n"
	}
	return "\n"
}

// lineIndent returns the white space at the start of the line of a position.
func lineIndent(text []byte, pos int) string {
	line := text[bytes.LastIndexByte(text[:pos], '\n')+1:]
	return string(line[:len(line)-len(bytes.TrimLeft(line, " \t"))])
}
