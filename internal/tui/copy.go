package tui

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// copyText puts t on the system clipboard: wl-copy (Wayland), xclip or xsel (X11), else the
// terminal's OSC 52 sequence (kitty, foot, wezterm, iTerm2, tmux with set-clipboard).
func copyText(t string) error {
	try := [][]string{}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		try = append(try, []string{"wl-copy"})
	}
	if os.Getenv("DISPLAY") != "" {
		try = append(try, []string{"xclip", "-selection", "clipboard"}, []string{"xsel", "--clipboard", "--input"})
	}
	for _, c := range try {
		if _, err := exec.LookPath(c[0]); err != nil {
			continue
		}
		cmd := exec.Command(c[0], c[1:]...)
		cmd.Stdin = strings.NewReader(t)
		var e bytes.Buffer
		cmd.Stderr = &e
		if err := cmd.Run(); err == nil {
			return nil
		}
	}
	tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		return errors.New("no clipboard tool (wl-copy, xclip, xsel) and no terminal")
	}
	defer tty.Close()
	_, err = fmt.Fprintf(tty, "\x1b]52;c;%s\x07", base64.StdEncoding.EncodeToString([]byte(t)))
	return err
}

// lastCodeBlock returns the contents of the last fenced (```) code block in s, or "".
func lastCodeBlock(s string) string {
	lines := strings.Split(s, "\n")
	var cur []string
	last, in := "", false
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			if in {
				last = strings.Join(cur, "\n")
				cur = nil
			}
			in = !in
			continue
		}
		if in {
			cur = append(cur, l)
		}
	}
	return last
}
