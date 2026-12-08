// Package ui wraps interactive prompts so commands can fall back cleanly
// when stdin is not a terminal.
package ui

import (
	"errors"
	"log/slog"
	"os"

	"charm.land/huh/v2"
	"golang.org/x/term"
)

// ErrAborted is returned when the user cancels a prompt.
var ErrAborted = errors.New("aborted")

// ErrNotInteractive is returned when a prompt is needed but stdin is not a terminal.
var ErrNotInteractive = errors.New("this step needs an interactive terminal (or pass the equivalent flags)")

// Interactive reports whether prompts can be shown.
func Interactive() bool {
	if os.Getenv("SIMPLEFIN_GO_NONINTERACTIVE") != "" {
		return false
	}
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

func accessible() bool { return os.Getenv("ACCESSIBLE") != "" }

func run(f huh.Field) error {
	if !Interactive() {
		return ErrNotInteractive
	}
	err := huh.NewForm(huh.NewGroup(f)).WithAccessible(accessible()).Run()
	if errors.Is(err, huh.ErrUserAborted) {
		return ErrAborted
	}
	return err
}

// Input asks for a line of text. def pre-fills the answer.
func Input(title, description, def string, validate func(string) error) (string, error) {
	v := def
	in := huh.NewInput().Title(title).Value(&v)
	if description != "" {
		in.Description(description)
	}
	if validate != nil {
		in.Validate(validate)
	}
	err := run(in)
	return v, err
}

// InputSuggest is Input with tab-completion suggestions.
func InputSuggest(title, description, def string, suggestions []string, validate func(string) error) (string, error) {
	v := def
	in := huh.NewInput().Title(title).Value(&v).Suggestions(suggestions)
	if description != "" {
		in.Description(description)
	}
	if validate != nil {
		in.Validate(validate)
	}
	err := run(in)
	return v, err
}

// Password asks for a secret.
func Password(title, description string, validate func(string) error) (string, error) {
	var v string
	in := huh.NewInput().Title(title).Value(&v).EchoMode(huh.EchoModePassword)
	if description != "" {
		in.Description(description)
	}
	if validate != nil {
		in.Validate(validate)
	}
	err := run(in)
	return v, err
}

// AssumeYes is set by the global -y/--yes flag: Accept returns true without
// prompting.
var AssumeYes bool

// Accept asks permission to go ahead (write files, delete data). With -y it
// is granted without asking; without a terminal it is refused, so scripts must
// pass -y. Use Confirm for questions whose answer is a setting.
func Accept(title, description string, def bool) (bool, error) {
	if AssumeYes {
		slog.Info("accepted automatically (--yes)", "prompt", title)
		return true, nil
	}
	return Confirm(title, description, def)
}

// Confirm asks a yes/no question.
func Confirm(title, description string, def bool) (bool, error) {
	v := def
	c := huh.NewConfirm().Title(title).Value(&v)
	if description != "" {
		c.Description(description)
	}
	err := run(c)
	return v, err
}

// Choice is a select option.
type Choice[T comparable] struct {
	Label string
	Value T
}

// Select asks the user to pick one option.
func Select[T comparable](title, description string, choices []Choice[T], def T) (T, error) {
	v := def
	opts := make([]huh.Option[T], len(choices))
	for i, c := range choices {
		opts[i] = huh.NewOption(c.Label, c.Value)
	}
	s := huh.NewSelect[T]().Title(title).Options(opts...).Value(&v)
	if len(choices) > 8 {
		s.Height(12).Filtering(false)
	}
	if description != "" {
		s.Description(description)
	}
	err := run(s)
	return v, err
}
