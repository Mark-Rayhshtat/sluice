package setup

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Prompter asks one yes/no question per action. The answer "a" (all) says
// yes to this and every later question; New(yes=true) starts in that state.
type Prompter struct {
	in  *bufio.Reader
	out io.Writer
	all bool
}

// NewPrompter reads answers from in and writes questions to out.
func NewPrompter(in io.Reader, out io.Writer, yes bool) *Prompter {
	return &Prompter{in: bufio.NewReader(in), out: out, all: yes}
}

// Confirm prints question and returns true for y/yes/a/all. Anything else,
// including an empty line and end of input, is no.
func (p *Prompter) Confirm(question string) (bool, error) {
	if p.all {
		fmt.Fprintf(p.out, "%s [y/N/a] a\n", question)
		return true, nil
	}
	fmt.Fprintf(p.out, "%s [y/N/a] ", question)
	line, err := p.in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	if errors.Is(err, io.EOF) && line == "" {
		fmt.Fprintln(p.out)
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	case "a", "all":
		p.all = true
		return true, nil
	}
	return false, nil
}
