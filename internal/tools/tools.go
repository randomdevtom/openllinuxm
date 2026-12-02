package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/randomdevtom/openllinuxm/internal/llm"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const maxOut = 12000 // characters of tool output sent back to the model

// Defs: the tool schemas, kept short: every word here is in every prompt. vision adds
// view_image (for models that can see images).
func Defs(vision bool) []any {
	fn := func(name, desc string, props map[string]any, req ...string) any {
		if req == nil {
			req = []string{} // "required": null trips strict schema checkers
		}
		return map[string]any{"type": "function", "function": map[string]any{
			"name": name, "description": desc,
			"parameters": map[string]any{"type": "object", "properties": props, "required": req},
		}}
	}
	desc := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	defs := []any{
		fn("read_file", "Read a text file. Big files: pass offset (first line, from 1) and limit (lines).",
			map[string]any{"path": desc("file path"), "offset": map[string]any{"type": "integer"}, "limit": map[string]any{"type": "integer"}}, "path"),
		fn("write_file", "Create or overwrite a file.", map[string]any{"path": desc("file path"), "content": desc("full content")}, "path", "content"),
		fn("append_file", "Append text to a file. Write big files in parts: write_file the first part, append_file the rest.",
			map[string]any{"path": desc("file path"), "content": desc("text to add")}, "path", "content"),
		fn("edit_file", "Replace one exact, unique snippet in a file. Prefer this to rewriting a file.",
			map[string]any{"path": desc("file path"), "old": desc("exact text to replace"), "new": desc("replacement")}, "path", "old", "new"),
		fn("list_files", "List a directory.", map[string]any{"path": desc("directory, default .")}),
		fn("delete_file", "Delete a file (the user confirms).", map[string]any{"path": desc("file path")}, "path"),
		fn("web_search", "Search the web; returns titles, URLs and snippets.",
			map[string]any{"query": desc("search terms")}, "query"),
		fn("web_fetch", "Fetch a web page as plain text.", map[string]any{"url": desc("page URL")}, "url"),
		fn("run", "Run a shell command; returns exit code and output.",
			map[string]any{"command": desc("bash command"), "timeout": map[string]any{"type": "integer", "description": "seconds, default 120"}}, "command"),
	}
	if vision {
		defs = append(defs, fn("view_image", "Look at an image file (screenshot, photo, diagram).", map[string]any{"path": desc("image path")}, "path"))
	}
	return defs
}

// fallback for servers without tool calling: the same tools as a fenced JSON block
const TextPrompt = "\nTo use a tool, reply with ONLY:\n```tool\n{\"tool\":\"NAME\",...args}\n```\n" +
	"Tools: read_file{path,offset,limit} write_file{path,content} append_file{path,content} edit_file{path,old,new} list_files{path} delete_file{path} web_search{query} web_fetch{url} run{command,timeout} view_image{path}. " +
	"One tool per reply; the result comes back as [tool_result]."

var textRe = regexp.MustCompile("(?s)```tool\\s*\\n(.*?)\\n```")

// ParseText turns a ```tool block into a ToolCall (name + JSON arguments).
func ParseText(s string) (*llm.ToolCall, error) {
	m := textRe.FindStringSubmatch(s)
	if m == nil {
		return nil, nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(m[1]), &obj); err != nil {
		return nil, fmt.Errorf("tool block is not valid JSON: %v", err)
	}
	name, _ := obj["tool"].(string)
	delete(obj, "tool")
	if name == "execute_command" {
		name = "run"
	}
	args, _ := json.Marshal(obj)
	tc := &llm.ToolCall{ID: fmt.Sprintf("text_%d", time.Now().UnixNano()), Type: "function"}
	tc.Function.Name, tc.Function.Arguments = name, string(args)
	return tc, nil
}

var dangerous = []string{"rm -rf /", "rm -rf ~", "rm -rf *", "mkfs", "dd if=", ":(){", "shutdown", "reboot", "poweroff", "> /dev/sd", "chmod -r 777 /", "sudo ",
	"rm -fr", "rm -r -f", "rm -rf $home", "rm -rf ./", "rm -rf .", "rm -rf ..", "-delete", "git reset --hard", "git clean -f", "git push -f", "git push --force",
	"| sh", "| bash", "|sh", "|bash", "crontab -r", "systemctl stop", "systemctl disable", "kill -9 -1", "pkill"}

// outside: path p (as the tools resolve it) is not inside dir
func outside(dir, p string) bool {
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "~") {
		return true
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	rel, err := filepath.Rel(dir, filepath.Clean(p))
	return err != nil || rel == ".." || strings.HasPrefix(rel, "../")
}

// NeedsConfirm says whether a call must be approved first, and why.
func NeedsConfirm(dir, name string, args map[string]any, yolo bool) (bool, string) {
	switch name {
	case "write_file", "append_file", "edit_file":
		// inside the project it just works; a write anywhere else (~/.bashrc, ~/.ssh) asks, yolo or not
		if outside(dir, Str(args["path"])) {
			return true, name + " outside the working folder: " + Str(args["path"])
		}
	case "delete_file":
		return true, "delete " + Str(args["path"])
	case "run":
		cmd := strings.ToLower(Str(args["command"]))
		for _, d := range dangerous {
			if strings.Contains(cmd, d) {
				return true, "run a risky command: " + Str(args["command"])
			}
		}
		if !yolo {
			return true, "run: " + Str(args["command"])
		}
	}
	return false, ""
}

// Str turns a JSON value into text.
func Str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

func clip(s string) string { return clipN(s, maxOut) }

// command output is capped lower: it is often a long dump, and every character of it has to be
// read by the model (on a CPU, a 12k-character dump costs about two minutes of prompt reading)
const maxRunOut = 4000

func clipN(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max/2] + fmt.Sprintf("\n... [%d characters cut; narrow the command (grep, head, sed -n) to see a part] ...\n", len(s)-max) + s[len(s)-max/2:]
}

// Run executes one call in dir and returns its result text (errors included).
func Run(ctx context.Context, dir, name string, args map[string]any) (string, bool) {
	p := func() string {
		path := Str(args["path"])
		if path == "" {
			path = "."
		}
		if strings.HasPrefix(path, "~/") {
			if h, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(h, path[2:])
			}
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		return path
	}
	fail := func(err error) (string, bool) { return "error: " + err.Error(), false }
	switch name {
	case "read_file":
		b, err := os.ReadFile(p())
		if err != nil {
			return fail(err)
		}
		return readText(b, num(args["offset"]), num(args["limit"]))
	case "write_file":
		path, content := p(), Str(args["content"])
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fail(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return fail(err)
		}
		return fmt.Sprintf("wrote %d lines", strings.Count(content, "\n")+1), true
	case "append_file":
		f, err := os.OpenFile(p(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return fail(err)
		}
		defer f.Close()
		n, err := f.WriteString(Str(args["content"]))
		if err != nil {
			return fail(err)
		}
		return fmt.Sprintf("appended %d bytes", n), true
	case "edit_file":
		path, old, nw := p(), Str(args["old"]), Str(args["new"])
		b, err := os.ReadFile(path)
		if err != nil {
			return fail(err)
		}
		s := string(b)
		switch n := strings.Count(s, old); {
		case old == "":
			return "error: old is empty", false
		case n == 0:
			if fixed, ok := looseReplace(s, old, nw); ok {
				if err := os.WriteFile(path, []byte(fixed), 0o644); err != nil {
					return fail(err)
				}
				return "edited " + Str(args["path"]) + " (matched with different indentation/spacing)", true
			}
			return "error: old text not found." + nearest(s, old), false
		case n > 1:
			return fmt.Sprintf("error: old text occurs %d times; include more context", n), false
		}
		if err := os.WriteFile(path, []byte(strings.Replace(s, old, nw, 1)), 0o644); err != nil {
			return fail(err)
		}
		return "edited " + Str(args["path"]), true
	case "list_files":
		ents, err := os.ReadDir(p())
		if err != nil {
			return fail(err)
		}
		var names []string
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() {
				n += "/"
			}
			names = append(names, n)
		}
		sort.Strings(names)
		if len(names) == 0 {
			return "(empty)", true
		}
		return clip(strings.Join(names, "\n")), true
	case "delete_file":
		if err := os.Remove(p()); err != nil {
			return fail(err)
		}
		return "deleted " + Str(args["path"]), true
	case "run":
		t := 120
		if v, ok := args["timeout"].(float64); ok && v > 0 {
			t = int(v)
		}
		if t > 1800 {
			t = 1800
		}
		cctx, cancel := context.WithTimeout(ctx, time.Duration(t)*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, "bash", "-c", Str(args["command"]))
		cmd.Dir = dir
		// Output goes to a file, not a pipe: a command that starts something in the
		// background ("python3 -m http.server &") leaves that process holding the pipe,
		// and waiting for the pipe to close would hang forever. With a file, Wait
		// returns when bash exits and the background process keeps running.
		f, ferr := os.CreateTemp("", "openllinuxm-run-*")
		if ferr != nil {
			return fail(ferr)
		}
		os.Remove(f.Name()) // the open handle is enough
		defer f.Close()
		cmd.Stdout, cmd.Stderr = f, f
		// Own process group, so a timeout or Esc stops everything the command started.
		// Its own session: no controlling terminal, so nothing it runs (sudo's password prompt,
		// ssh, git credential prompts, pagers) can draw over the UI or eat keys through /dev/tty.
		// A new session is also a new process group, so the kill below still reaches everything.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Env = append(os.Environ(), "PAGER=cat", "GIT_PAGER=cat", "MANPAGER=cat", "SYSTEMD_PAGER=cat",
			"GIT_TERMINAL_PROMPT=0", "NO_COLOR=1", "CLICOLOR=0")
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		err := cmd.Run()
		out, _ := os.ReadFile("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				code = -1
			}
		}
		if cctx.Err() == context.DeadlineExceeded {
			return fmt.Sprintf("error: timed out after %ds\n%s", t, clipN(string(out), maxRunOut)), false
		}
		res := strings.TrimRight(string(out), "\n")
		if res == "" {
			res = "(no output)"
		}
		return fmt.Sprintf("exit %d\n%s", code, clipN(res, maxRunOut)), code == 0
	case "web_search":
		q := Str(args["query"])
		if q == "" {
			return "error: query is empty", false
		}
		out, err := webSearch(ctx, q, 8)
		if err != nil {
			return fail(err)
		}
		return clip(out), true
	case "web_fetch":
		out, err := webFetch(ctx, Str(args["url"]))
		if err != nil {
			return fail(err)
		}
		return clip(out), true
	case "view_image": // the agent attaches the image itself; this only checks the file
		if _, err := ImageArg(dir, args); err != nil {
			return fail(err)
		}
		return "image: " + Str(args["path"]), true
	}
	return fmt.Sprintf("error: unknown tool %q", name), false
}

// num reads an integer argument (JSON numbers arrive as float64, some models send strings)
func num(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

// readText returns a file's text, or a window of its lines. A file too big to send whole shows
// its start and end and says how to read the rest, instead of silently cutting the middle.
func readText(b []byte, offset, limit int) (string, bool) {
	head := b
	if len(head) > 8192 {
		head = head[:8192]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return fmt.Sprintf("error: binary file (%d bytes), not shown", len(b)), false
	}
	s := string(b)
	if offset <= 0 && limit <= 0 && len(s) <= maxOut {
		return s, true
	}
	lines := strings.SplitAfter(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	total := len(lines)
	if offset <= 0 && limit <= 0 { // too big: the start, the end, and the line count
		out := clip(s)
		return out + fmt.Sprintf("\n[file has %d lines; read the cut part with offset and limit]", total), true
	}
	if offset < 1 {
		offset = 1
	}
	if offset > total {
		return fmt.Sprintf("error: offset %d is past the end (the file has %d lines)", offset, total), false
	}
	end := total
	if limit > 0 && offset-1+limit < total {
		end = offset - 1 + limit
	}
	var w strings.Builder
	n := offset - 1
	for ; n < end && w.Len() < maxOut; n++ {
		w.WriteString(lines[n])
	}
	if n < total {
		fmt.Fprintf(&w, "\n[lines %d-%d of %d]", offset, n, total)
	}
	return w.String(), true
}

// looseReplace: when the exact text is not found, a match that differs only in the whitespace at
// the ends of lines and in indentation, if there is exactly one, is replaced (re-indented the
// same way). Small models often get the indentation of a snippet slightly wrong.
func looseReplace(s, old, nw string) (string, bool) {
	norm := func(l string) string { return strings.TrimSpace(l) }
	ol := strings.Split(strings.Trim(old, "\n"), "\n")
	if len(ol) == 0 || strings.TrimSpace(old) == "" {
		return "", false
	}
	sl := strings.Split(s, "\n")
	found := -1
	for i := 0; i+len(ol) <= len(sl); i++ {
		ok := true
		for j := range ol {
			if norm(sl[i+j]) != norm(ol[j]) {
				ok = false
				break
			}
		}
		if ok {
			if found >= 0 {
				return "", false // not unique
			}
			found = i
		}
	}
	if found < 0 {
		return "", false
	}
	// re-indent: the file's indentation of the first line replaces the snippet's
	indent := func(l string) string { return l[:len(l)-len(strings.TrimLeft(l, " \t"))] }
	fileInd, oldInd := indent(sl[found]), indent(ol[0])
	nl := strings.Split(strings.Trim(nw, "\n"), "\n")
	for i, l := range nl {
		if strings.HasPrefix(l, oldInd) {
			nl[i] = fileInd + l[len(oldInd):]
		}
	}
	if strings.Trim(nw, "\n") == "" {
		nl = nil
	}
	out := append(append(append([]string{}, sl[:found]...), nl...), sl[found+len(ol):]...)
	return strings.Join(out, "\n"), true
}

// nearest shows the lines of the file closest to the snippet's first line, numbered, so the
// model can copy them without reading the whole file again
func nearest(s, old string) string {
	first := ""
	for _, l := range strings.Split(old, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			first = t
			break
		}
	}
	if first == "" {
		return ""
	}
	sl := strings.Split(s, "\n")
	best, bestScore := -1, 0
	for i, l := range sl {
		if sc := common(strings.TrimSpace(l), first); sc > bestScore {
			best, bestScore = i, sc
		}
	}
	if best < 0 || bestScore < len(first)/2 {
		return " Read the file and copy the text exactly."
	}
	lo, hi := best-3, best+strings.Count(old, "\n")+4
	if lo < 0 {
		lo = 0
	}
	if hi > len(sl) {
		hi = len(sl)
	}
	var b strings.Builder
	b.WriteString(" The closest lines in the file are:\n")
	for i := lo; i < hi; i++ {
		fmt.Fprintf(&b, "%d: %s\n", i+1, sl[i])
	}
	b.WriteString("Copy old from these exactly (without the line numbers).")
	return b.String()
}

// common: length of the longest common prefix or suffix of two strings, a cheap similarity
func common(a, b string) int {
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	q := 0
	for q < len(a) && q < len(b) && a[len(a)-1-q] == b[len(b)-1-q] {
		q++
	}
	if q > p {
		return q
	}
	return p
}
