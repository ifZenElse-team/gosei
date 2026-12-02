package main

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
)

// ui is the visual language of the CLI: how a question, an answer, a step
// of work and the closing notes look. Everything a command prints for a
// person goes through it, so that the output is one coherent flow.
//
// Colours follow the terminal: a pipe, a file or NO_COLOR get plain text.
type ui struct {
	out   io.Writer
	fancy bool // a person is watching a terminal: animate the progress

	accent, ok, fail, muted, strong lipgloss.Style
}

// The accent is the blue of the Go gopher.
const accentColor = lipgloss.Color("#00ADD8")

func newUI(e env) *ui {
	r := lipgloss.NewRenderer(e.stdout)
	return &ui{
		out:    e.stdout,
		fancy:  e.interactive && !e.accessible,
		accent: r.NewStyle().Foreground(accentColor).Bold(true),
		ok:     r.NewStyle().Foreground(lipgloss.Color("#3FB950")),
		fail:   r.NewStyle().Foreground(lipgloss.Color("#F85149")),
		muted:  r.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#6E7781", Dark: "#8B949E"}),
		strong: r.NewStyle().Bold(true),
	}
}

const (
	markDone = "✔"
	markFail = "✖"
	markSkip = "–"
	// labelWidth aligns the values of answers and of the summary.
	labelWidth = 14
)

// intro opens the flow.
func (u *ui) intro(what string) {
	name := "gosei"
	if v := version(); releaseVersion.MatchString(v) {
		name += " " + v
	}
	fmt.Fprintf(u.out, "\n  %s %s\n\n", u.accent.Render(name), u.muted.Render("· "+what))
}

// answered records the answer to a question as one line that stays on
// screen.
func (u *ui) answered(label, value string) {
	if value == "" {
		value = u.muted.Render("none")
	}
	fmt.Fprintf(u.out, "  %s %s %s\n", u.ok.Render(markDone), u.muted.Render(pad(label)), value)
}

// fact states something about what is there already.
func (u *ui) fact(label, value string) {
	if value == "" {
		value = u.muted.Render("none")
	}
	fmt.Fprintf(u.out, "  %s %s %s\n", u.muted.Render("·"), u.muted.Render(pad(label)), value)
}

// done reports something that was done, without the ceremony of a step.
func (u *ui) done(what string) {
	fmt.Fprintf(u.out, "  %s %s\n", u.ok.Render(markDone), what)
}

// manual tells the user what to do by hand, with the lines to add.
func (u *ui) manual(why string, lines ...string) {
	fmt.Fprintf(u.out, "  %s %s\n\n", u.fail.Render("!"), why)
	for _, line := range lines {
		fmt.Fprintf(u.out, "      %s\n", line)
	}
	fmt.Fprintln(u.out)
}

// places lists where things are: a name, an address and an optional hint.
func (u *ui) places(rows [][3]string) {
	width := 0
	for _, row := range rows {
		width = max(width, len([]rune(row[1])))
	}
	fmt.Fprintln(u.out)
	for _, row := range rows {
		line := "  " + u.strong.Render(pad(row[0])) + " " + u.accent.Render(row[1])
		if row[2] != "" {
			line += strings.Repeat(" ", width-len([]rune(row[1]))) + u.muted.Render("   "+row[2])
		}
		fmt.Fprintln(u.out, line)
	}
}

// commands lists commands with what they do, under a heading. A command
// and its comment are separated by "  # ".
func (u *ui) commands(heading string, commands []string) {
	fmt.Fprintf(u.out, "\n  %s\n", u.muted.Render(heading))
	width := 0
	for _, c := range commands {
		command, _, _ := strings.Cut(c, "  # ")
		width = max(width, len([]rune(command)))
	}
	for _, c := range commands {
		command, comment, _ := strings.Cut(c, "  # ")
		line := "    " + u.accent.Render(command)
		if comment != "" {
			line += strings.Repeat(" ", width-len([]rune(command))) + u.muted.Render("   "+comment)
		}
		fmt.Fprintln(u.out, line)
	}
	fmt.Fprintln(u.out)
}

// rule draws a labelled line: what follows belongs to something else.
func (u *ui) rule(label string) {
	fmt.Fprintf(u.out, "\n  %s\n\n", u.muted.Render("── "+label+" "+strings.Repeat("─", 60-len([]rune(label)))))
}

// note prints a line of secondary importance.
func (u *ui) note(text string) {
	fmt.Fprintf(u.out, "  %s\n", u.muted.Render(text))
}

// step runs a piece of work and reports it: a spinner while it runs (when
// someone is watching), then one line with the outcome. fn returns a short
// detail for that line, e.g. "14 files".
func (u *ui) step(doing, done string, fn func() (detail string, err error)) error {
	start := time.Now()
	stop := u.spin(doing)
	detail, err := fn()
	stop()

	if err != nil {
		fmt.Fprintf(u.out, "  %s %s\n", u.fail.Render(markFail), doing)
		return err
	}
	line := done
	if detail != "" {
		line += " " + u.muted.Render("· "+detail)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		line += " " + u.muted.Render("· "+elapsed.Round(100*time.Millisecond).String())
	}
	fmt.Fprintf(u.out, "  %s %s\n", u.ok.Render(markDone), line)
	return nil
}

// skipped reports a step that was not needed.
func (u *ui) skipped(what, why string) {
	fmt.Fprintf(u.out, "  %s %s %s\n", u.muted.Render(markSkip), u.muted.Render(what), u.muted.Render("· "+why))
}

// spin animates a line until the returned function is called, then erases
// it. Without a watching person it does nothing.
func (u *ui) spin(text string) (stop func()) {
	if !u.fancy {
		return func() {}
	}
	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		ticker := time.NewTicker(80 * time.Millisecond)
		defer ticker.Stop()
		for i := 0; ; i++ {
			fmt.Fprintf(u.out, "\r  %s %s", u.accent.Render(frames[i%len(frames)]), text)
			select {
			case <-done:
				// Erase the line: the outcome is printed in its place.
				fmt.Fprint(u.out, "\r\x1b[2K")
				return
			case <-ticker.C:
			}
		}
	})
	return func() {
		close(done)
		wg.Wait()
	}
}

// outro closes the flow: what was made and what to do next.
func (u *ui) outro(headline string, commands []string, facts [][2]string) {
	fmt.Fprintf(u.out, "\n  %s %s\n", u.ok.Render(markDone), u.strong.Render(headline))
	if len(commands) > 0 {
		u.commands("Next steps", commands)
	}
	if len(facts) > 0 {
		for _, f := range facts {
			fmt.Fprintf(u.out, "  %s %s\n", u.muted.Render(pad(f[0])), f[1])
		}
	}
	fmt.Fprintln(u.out)
}

func pad(label string) string {
	if n := labelWidth - len([]rune(label)); n > 0 {
		return label + strings.Repeat(" ", n)
	}
	return label
}

// theme is the look of the questions: the accent on what is being asked
// and what is selected, everything else quiet.
func theme() *huh.Theme {
	t := huh.ThemeBase()
	muted := lipgloss.AdaptiveColor{Light: "#6E7781", Dark: "#8B949E"}
	red := lipgloss.Color("#F85149")

	f := &t.Focused
	// The bar of the question stands in the column of the check marks of
	// the answers above it.
	f.Base = f.Base.BorderForeground(accentColor).PaddingLeft(1).MarginLeft(2)
	f.Title = f.Title.Foreground(accentColor).Bold(true)
	f.Description = f.Description.Foreground(muted)
	f.ErrorIndicator = f.ErrorIndicator.Foreground(red)
	f.ErrorMessage = f.ErrorMessage.Foreground(red)
	f.SelectSelector = f.SelectSelector.Foreground(accentColor)
	f.SelectedOption = f.SelectedOption.Foreground(accentColor)
	f.NextIndicator = f.NextIndicator.Foreground(accentColor)
	f.PrevIndicator = f.PrevIndicator.Foreground(accentColor)
	f.FocusedButton = f.FocusedButton.Foreground(lipgloss.Color("#FFFFFF")).Background(accentColor).Bold(true)
	f.BlurredButton = f.BlurredButton.Foreground(muted)
	f.TextInput.Cursor = f.TextInput.Cursor.Foreground(accentColor)
	f.TextInput.Prompt = f.TextInput.Prompt.Foreground(accentColor)
	f.TextInput.Placeholder = f.TextInput.Placeholder.Foreground(muted)

	t.Blurred = t.Focused
	t.Blurred.Base = t.Blurred.Base.BorderStyle(lipgloss.HiddenBorder())
	t.Help.ShortKey = t.Help.ShortKey.Foreground(muted)
	t.Help.ShortDesc = t.Help.ShortDesc.Foreground(muted)
	t.Help.ShortSeparator = t.Help.ShortSeparator.Foreground(muted)
	return t
}
