package policy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The README's safety rules and this package are held together here. Every rule under "## Safety
// rules" carries an ID (**VM-1**; a rule inside another, **VM-6.1**), and every Can* function
// names, in a "// README:" comment, the IDs of the rules it checks, or says it has no rule of its
// own. An ID is a name, not a position: the rules need not be in order.

var (
	// a rule: a bullet, its ID in bold, its text
	ruleRe = regexp.MustCompile(`^( *)- \*\*([A-Z]+-[0-9]+(?:\.[0-9]+)?)\*\* \S`)
	// what follows "// README:": the IDs in brackets, then the rules in a few words
	tagRe = regexp.MustCompile(`^\[([A-Z0-9., -]+)\] \S`)
	// a policy function: CanStart, not a Canonical… helper
	canRe = regexp.MustCompile(`^Can[A-Z]`)
)

const (
	tagPrefix = "// README:"
	noRule    = "no rule of its own."
)

// readmeRules reads the IDs of the README's safety rules, failing on a rule without an ID, an ID
// used twice, and a rule inside another that is not named after it (VM-6.1 belongs under VM-6).
func readmeRules(t *testing.T) map[string]bool {
	t.Helper()
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	inside, parent := false, ""
	for i, line := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(line, "## "):
			inside, parent = strings.HasPrefix(line, "## Safety rules"), ""
			continue
		case strings.HasPrefix(line, "### "):
			parent = ""
			continue
		case !inside || !strings.HasPrefix(strings.TrimLeft(line, " "), "- "):
			continue
		}
		m := ruleRe.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("README.md:%d: a safety rule without an ID (- **VM-1** …): %.60s", i+1, line)
			continue
		}
		indent, id := m[1], m[2]
		if ids[id] {
			t.Errorf("README.md:%d: the ID %s is used twice", i+1, id)
		}
		ids[id] = true
		top, _, nested := strings.Cut(id, ".")
		switch {
		case indent == "" && nested:
			t.Errorf("README.md:%d: %s is not inside another rule, so its ID takes no dot", i+1, id)
		case indent == "":
			parent = id
		case !nested || top != parent:
			t.Errorf("README.md:%d: %s is inside %q, so its ID is that one, a dot and a number", i+1, id, parent)
		}
	}
	if len(ids) == 0 {
		t.Fatal(`README.md: no rule under "## Safety rules"`)
	}
	return ids
}

// Every "// README:" comment in this package names rules the README has, and every Can* function
// carries one and has a row in failClosedRows, so a new rule cannot skip the matrix.
func TestREADMETagsNameTheRules(t *testing.T) {
	rules := readmeRules(t)
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	funcs := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, group := range f.Comments {
			for _, c := range group.List {
				rest, ok := strings.CutPrefix(c.Text, tagPrefix)
				if !ok {
					continue
				}
				rest = strings.TrimSpace(rest)
				if rest == noRule || strings.HasPrefix(rest, noRule+" ") {
					continue
				}
				m := tagRe.FindStringSubmatch(rest)
				if m == nil {
					t.Errorf("%s: a %s comment opens with its rules' IDs in brackets ([VM-1] …) or says %q",
						fset.Position(c.Pos()), tagPrefix, noRule)
					continue
				}
				for id := range strings.SplitSeq(m[1], ",") {
					if id = strings.TrimSpace(id); !rules[id] {
						t.Errorf("%s: %s names %q, which is no rule in the README", fset.Position(c.Pos()), tagPrefix, id)
					}
				}
			}
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !canRe.MatchString(fn.Name.Name) {
				continue
			}
			funcs++
			if !slices.ContainsFunc(failClosedRows, func(c failClosed) bool { return strings.Fields(c.name)[0] == fn.Name.Name }) {
				t.Errorf("%s: %s has no row in failClosedRows", fset.Position(fn.Pos()), fn.Name.Name)
			}
			tagged := fn.Doc != nil && func() bool {
				for _, c := range fn.Doc.List {
					if strings.HasPrefix(c.Text, tagPrefix) {
						return true
					}
				}
				return false
			}()
			if !tagged {
				t.Errorf("%s: %s has no %s comment", fset.Position(fn.Pos()), fn.Name.Name, tagPrefix)
			}
		}
	}
	if funcs == 0 {
		t.Fatal("no Can* function found: the test reads the wrong directory")
	}
}
