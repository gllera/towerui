package web

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/tower"
)

// towerAddr is what a client types to reach Tower: the configured address, or "tower".
func (s *Server) towerAddr() string {
	if s.opt.TowerAddr != "" {
		return s.opt.TowerAddr
	}
	return "tower"
}

// listField turns a typed list (spaces, commas or semicolons between items) into the property's
// ;-separated form.
func listField(v string) string {
	return strings.Join(strings.FieldsFunc(strings.TrimSpace(v), func(r rune) bool { return strings.ContainsRune(" \t\n\r,;", r) }), ";")
}

// listItems is listField split into its items; nil when there are none.
func listItems(v string) []string {
	if l := listField(v); l != "" {
		return strings.Split(l, ";")
	}
	return nil
}

// oneToken refuses a field with whitespace in it: the property value is space-separated key=value
// tokens, so such a field would read back as two (and could smuggle a key in).
func oneToken(what, v string) error {
	if strings.IndexFunc(v, unicode.IsSpace) >= 0 {
		return &policy.Refusal{Msg: fmt.Sprintf("%s %q: no spaces", what, v)}
	}
	return nil
}

// validSambaUser checks a posted account name's shape before anything is decided on it.
func validSambaUser(u string) error {
	if u == "" {
		return &policy.Refusal{Msg: "choose an account"}
	}
	if tower.ValidOwner(u) != nil {
		return &policy.Refusal{Msg: fmt.Sprintf("account %q: lowercase letters, digits, _ - only", u)}
	}
	return nil
}

// sambaPassword sets an account's Samba password, adding its passdb entry when it has none. The
// password is typed twice and goes to smbpasswd on stdin only: never in argv, a log or the audit.
func (s *Server) sambaPassword(w http.ResponseWriter, r *http.Request) {
	const back = "/shares"
	user := r.PostFormValue("user")
	if err := validSambaUser(user); err != nil {
		s.refuseInput(w, r, back, "smbpasswd", user, err)
		return
	}
	pass, pre := newPassphrase(r)
	s.mutate(w, r, mutation{Back: back, Action: "smbpasswd", Target: user, Pre: pre}, func(_ *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanSetSambaPassword(st, user); err != nil {
			return outcome{}, err
		}
		ctx, cancel := detached(r, 60*time.Second)
		defer cancel()
		return outcome{Msg: "Samba password set for " + user}, tower.SetSambaPassword(ctx, s.opt.Runner, user, pass)
	})
}

// sambaRemove deletes an account's passdb entry (smbpasswd -x); towerOS's own users and anyone a
// towerui share names are kept.
func (s *Server) sambaRemove(w http.ResponseWriter, r *http.Request) {
	const back = "/shares"
	user := r.PostFormValue("user")
	if err := validSambaUser(user); err != nil {
		s.refuseInput(w, r, back, "smbpasswd-remove", user, err)
		return
	}
	s.mutate(w, r, mutation{Back: back, Action: "smbpasswd-remove", Target: user}, func(_ *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanRemoveSambaUser(st, user); err != nil {
			return outcome{}, err
		}
		return outcome{Msg: "Samba password removed for " + user}, s.run(r, 60*time.Second, tower.ArgvSmbPasswdRemove(user))
	})
}

// protoState is one protocol's line on the Shares tab: served, or why not.
type protoState struct {
	Name string // SMB or NFS
	OK   bool
	Why  string
}

// sambaUser is one name on the Shares tab's Samba users line: a login account (with a password
// or not) or a passdb entry whose account is gone.
type sambaUser struct {
	Name      string
	Password  bool // it has a passdb entry
	NoAccount bool // a passdb entry with no Tower account behind it
	Image     bool // towerOS's own smb.conf names it
	Removable bool // CanRemoveSambaUser: the Remove button is offered
}

// Settable is true when some account can be given a Samba password (the modal's select is not empty).
func (d sharesTab) Settable() bool {
	return slices.ContainsFunc(d.Samba, func(u sambaUser) bool { return !u.NoAccount })
}

// AnyRemovable is true when some passdb entry may be removed here.
func (d sharesTab) AnyRemovable() bool {
	return slices.ContainsFunc(d.Samba, func(u sambaUser) bool { return u.Removable })
}

// Kept lists the users with a password that are not removable here (the image's own, or named by a
// towerui share), so the modal can say why they have no Remove button.
func (d sharesTab) Kept() []string {
	var out []string
	for _, u := range d.Samba {
		if u.Password && !u.Removable {
			out = append(out, u.Name)
		}
	}
	return out
}

// ownerWords is where a share's writes land, for a share with a chosen owner ("" for the default).
func ownerWords(owner string) string {
	if owner == "" {
		return ""
	}
	return "; files belong to " + owner
}

// smbAccess words an SMB share's access for the page.
func smbAccess(v tower.SMBShare, owner string) string {
	var a string
	switch v.Access {
	case "guest-rw":
		a = "anyone reads and writes"
	case "guest-ro":
		a = "anyone reads"
		if len(v.Users) > 0 {
			a += "; " + strings.Join(v.Users, ", ") + " writes"
		}
	default:
		switch {
		case len(v.Readers) == 0:
			a = "only " + strings.Join(v.Users, ", ") + ", read and write"
		case len(v.Users) == 0:
			a = "only " + strings.Join(v.Readers, ", ") + ", read-only"
		default:
			a = "only " + strings.Join(v.Users, ", ") + " (read and write) and " + strings.Join(v.Readers, ", ") + " (read-only)"
		}
	}
	if v.Hidden {
		a += "; not listed"
	}
	return a + ownerWords(owner)
}

func nfsAccess(v tower.NFSShare, owner string) string {
	a := "read-only"
	if v.RW {
		a = "read-write"
	}
	return "for " + strings.Join(v.Clients, ", ") + ", " + a + ownerWords(owner)
}

// noOwner is the note of a share whose owner Tower has no account for: it is not in the file.
func noOwner(st *tower.State, owner string) string {
	if st.Shares.Account(owner) == nil {
		return "not served: no account " + owner + " on Tower"
	}
	return ""
}

// buildSamba is the Samba users line: every login account (nobody is the guests' and gets no
// password), then any passdb entry whose account is gone.
func buildSamba(st *tower.State) []sambaUser {
	var out []sambaUser
	add := func(name string, noAccount bool) {
		// Remove is offered only where the handler takes the name: a passdb entry outside the
		// account shape (a machine account "pc$", an uppercase name) is listed without it.
		removable := validSambaUser(name) == nil && policy.CanRemoveSambaUser(st, name) == nil
		out = append(out, sambaUser{Name: name, Password: st.Shares.HasUser(name), NoAccount: noAccount,
			Image: slices.Contains(st.Shares.ImageUsers, name), Removable: removable})
	}
	for _, a := range st.Shares.Accounts {
		if a.Name != tower.DefaultOwner {
			add(a.Name, false)
		}
	}
	for _, u := range st.Shares.Users {
		if u != tower.DefaultOwner && st.Shares.Account(u) == nil {
			add(u, true)
		}
	}
	return out
}

// ShareSummary is, for towerui check, a line with the protocols' states and the files probed, then
// one per share as the Shares tab lists them: its name, folder and protocols, then towerOS's or
// why the files leave it out (its flag, or an owner Tower lacks).
func ShareSummary(st *tower.State, addr string) []string {
	d := buildSharesTab(st, addr)
	out := []string{fmt.Sprintf("shares smb=%s nfs=%s files %s %s", d.SMB.Why, d.NFS.Why, st.Shares.Paths.SMB, st.Shares.Paths.NFS)}
	for _, r := range d.Shares {
		folder, tail := r.Folder, ""
		if folder == "" {
			folder = "-"
		}
		switch {
		case r.Image:
			tail = "towerOS's"
		case r.Flag != "":
			tail = "[" + r.Flag + "]"
		case r.Note != "":
			tail = "[" + r.Note + "]"
		}
		out = append(out, strings.TrimRight(fmt.Sprintf("share %-16s %-32s %-7s %s", r.Name, folder, r.Protocols(), tail), " "))
	}
	return out
}
