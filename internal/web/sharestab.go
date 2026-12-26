package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// The Shares tab (shares tab design §9): the two servers' states, one row per share (towerOS's own
// from its smb.conf, then towerui's folder shares by name), the New share and Edit panels, and the
// Samba users. A folder share is recorded as towerui:share:<key> on the dataset holding its folder;
// a change writes the record and the SMB file in one run of the share script, then the NFS file in
// a second, both rendered from the fresh state with the change applied.

// protoView is one protocol icon on a share's row: what a client connects to and who may do what,
// in its tip, and why that protocol does not serve the share now ("" when it does).
type protoView struct {
	Proto, Icon  string // "SMB" or "NFS", and its icon
	Conn, Access string
	Off          string
	Left         bool // its file lacks the share (a name towerOS's smb.conf has, a run that broke off), not merely its server down
}

// folderRow is one share on the Shares tab.
type folderRow struct {
	ID       string             // its panel is edit-<ID>; "" for towerOS's own, which has none
	Name     string             // the share's name; an unreadable record's key
	Key      string             // the record's key (towerui:share:<key>)
	Holder   string             // the dataset carrying the record
	Folder   string             // absolute; "" when unknown
	Image    bool               // towerOS's own, from its smb.conf
	Raw      string             // an unreadable record's text
	Share    *tower.FolderShare // nil for towerOS's own and an unreadable record
	Flag     string             // tower.ShareFlag: why the files leave it out
	Note     string             // why the files leave out a share with no flag (an owner Tower lacks)
	KeptMode string             // the folder's mode from before a writable share made it 0777
	ModeLost string             // why unsharing drops KeptMode rather than putting it back (keptModeLost)
	Led      string             // on: served; off: recorded, but none of its protocols is served now; bad: left out
	State    string             // the light's words
	Protos   []protoView
	Form     shareForm // the Edit panel's fields
}

// Editable is true when the row opens an Edit panel: a readable share with no flag, or one whose
// folder is missing, which saving recreates (design §6). Any other flag, unreadable included,
// offers only Unshare, as policy.CanShareEdit allows.
func (r folderRow) Editable() bool {
	return r.Share != nil && (r.Flag == "" || r.Flag == tower.FlagMissing)
}

// Protocols names the protocols the share is recorded with ("smb", "nfs", "smb,nfs"), "-" for an
// unreadable record.
func (r folderRow) Protocols() string {
	var p []string
	for _, v := range r.Protos {
		p = append(p, strings.ToLower(v.Proto))
	}
	if len(p) == 0 {
		return "-"
	}
	return strings.Join(p, ",")
}

// shareForm is what a New share or Edit panel's fields show: a share's settings, or a new share's
// defaults (SMB on, anyone reads; NFS off, for anybody).
type shareForm struct {
	Owner                           string
	SMB                             bool
	Access, Users, Readers, Comment string
	Listed                          bool
	NFS                             bool
	Clients                         string
	RW                              bool
}

func formOf(s *tower.FolderShare) shareForm {
	f := shareForm{SMB: true, Access: "guest-ro", Listed: true, Clients: "*"}
	if s == nil {
		return f
	}
	f.Owner, f.SMB, f.NFS = s.Owner, s.SMB != nil, s.NFS != nil
	if v := s.SMB; v != nil {
		f.Access, f.Users, f.Readers, f.Comment, f.Listed = v.Access, strings.Join(v.Users, " "), strings.Join(v.Readers, " "), v.Comment, !v.Hidden
	}
	if v := s.NFS; v != nil {
		f.Clients, f.RW = strings.Join(v.Clients, " "), v.RW
	}
	return f
}

// sharesTab is the Shares tab: the servers' states, the Samba users and the shares.
type sharesTab struct {
	SMB, NFS protoState
	Read     bool            // the shares section was read: the fields below are known
	Accounts []tower.Account // Tower's accounts an owner may be
	Users    []string        // the passdb users
	Samba    []sambaUser     // the Samba users line, accounts first
	Shares   []folderRow
	Suggest  []string    // mount points a new share may take, the folder field's suggestions
	Retry    *shareRetry // a New share or Edit form shown again at the top, with its error
}

// shareRetry is a New share or Edit form refused or failed once Tower's state was read, as it was
// posted: a page rendered from the POST cannot reopen the panel it came from without a script, so
// the Shares tab shows it as a card at its top instead (shareFailed).
type shareRetry struct {
	New         bool   // a New share form: its name and folder are typed; an Edit form keeps them
	Name        string // as posted to New share; an Edit form's share, its key when it has no record
	Folder      string // as posted to New share; an Edit form's share's, "" when it has no record
	Holder, Key string // as posted by an Edit form: the record it changes
	Form        shareForm
}

// OwnerOptions lists the owner select's entries for a share whose owner is current.
func (d sharesTab) OwnerOptions(current string) []ownerOption {
	return ownerOptions(d.Accounts, d.Read, current)
}

// NewForm is the New share panel's fields.
func (d sharesTab) NewForm() shareForm { return formOf(nil) }

func buildSharesTab(st *tower.State, addr string) sharesTab {
	d := sharesTab{SMB: protoState{Name: "SMB", OK: true, Why: "served"}, NFS: protoState{Name: "NFS", OK: true, Why: "served"}}
	if bad, unread := st.Errors["shares"]; unread {
		// The probe did not run or could not be read: nothing below is known.
		d.SMB, d.NFS = protoState{Name: "SMB", Why: "unknown: " + bad}, protoState{Name: "NFS", Why: "unknown: " + bad}
		return d
	}
	if err := policy.SMBServed(st); err != nil {
		d.SMB.OK, d.SMB.Why = false, err.Error()
	}
	if err := policy.NFSServed(st); err != nil {
		d.NFS.OK, d.NFS.Why = false, err.Error()
	}
	d.Read, d.Accounts, d.Users, d.Samba = true, st.Shares.Accounts, st.Shares.Users, buildSamba(st)
	smbOff, nfsOff := "", ""
	if !d.SMB.OK {
		smbOff = "not served: SMB is " + d.SMB.Why
	}
	if !d.NFS.OK {
		nfsOff = "not served: NFS is " + d.NFS.Why
	}
	// Without the datasets or the mounts each folder share would read as on another dataset now
	// (or not mounted), and the policy refuses every change: the rows say their state is not read
	// and offer nothing (final review M3).
	notRead := ""
	for _, k := range []string{"datasets", "mounts"} {
		if _, bad := st.Errors[k]; bad && notRead == "" {
			notRead = "not read: Tower's " + k + " could not be read"
		}
	}
	for _, sec := range st.Shares.Sections {
		if strings.EqualFold(sec, "global") {
			continue
		}
		d.Shares = append(d.Shares, folderRow{Name: sec, Folder: st.Shares.ImagePaths[sec], Image: true, Led: "on", State: "served by towerOS's own smb.conf",
			Protos: []protoView{{Proto: "SMB", Icon: "smb", Conn: `\\` + addr + `\` + sec, Access: "towerOS's own share"}}})
	}
	ids := map[string]int{}
	for _, rec := range st.Shares.Records {
		row := folderRow{ID: rec.Key, Name: rec.Key, Key: rec.Key, Holder: rec.Holder, Folder: rec.Folder, KeptMode: rec.Mode, Flag: st.ShareFlag(rec), ModeLost: keptModeLost(st, &rec)}
		if ids[rec.Key]++; ids[rec.Key] > 1 { // the same key set by hand on a second dataset; no key has a "/"
			row.ID = fmt.Sprintf("%s/%d", rec.Key, ids[rec.Key])
		}
		if notRead != "" {
			row.ID, row.Flag = "", ""
		}
		s, err := tower.ParseShare(rec.Value)
		if err != nil {
			row.Raw = rec.Value
		} else {
			row.Name, row.Share, row.Form = s.Name, &s, formOf(&s)
			left := notRead // why the files leave the whole share out, or why it is not known
			switch {
			case left != "":
			case row.Flag != "":
				left = "not served: " + row.Flag
			default:
				row.Note = noOwner(st, s.Owner)
				left = row.Note
			}
			off := func(served string) string { return cond(left != "", left, served) }
			inFile := func(p protoView, proto, name string) protoView {
				if p.Off == "" && !st.Shares.InFile(proto, name, rec.Folder) {
					p.Off, p.Left = "not served: "+st.Shares.Paths.File(proto)+" on Tower lacks it", true
				}
				return p
			}
			if s.SMB != nil {
				p := protoView{Proto: "SMB", Icon: "smb", Conn: `\\` + addr + `\` + s.Name, Access: smbAccess(*s.SMB, s.Owner), Off: off(smbOff)}
				if left == "" && st.Shares.HasSection(s.Name) { // tower.RenderFolderShares leaves it out of the SMB file
					p.Off, p.Left = "left out: towerOS's own smb.conf has a share named "+s.Name, true
				}
				row.Protos = append(row.Protos, inFile(p, "smb", s.Name))
			}
			if s.NFS != nil {
				row.Protos = append(row.Protos, inFile(protoView{Proto: "NFS", Icon: "nfs", Conn: addr + ":" + rec.Folder, Access: nfsAccess(*s.NFS, s.Owner), Off: off(nfsOff)}, "nfs", s.Name))
			}
		}
		row.Led, row.State = shareLight(row)
		if notRead != "" {
			row.Led, row.State = "unknown", notRead
		}
		d.Shares = append(d.Shares, row)
	}
	for _, ds := range st.Datasets {
		if ds.Volume || ds.MountedOn == "" {
			continue
		}
		if _, err := policy.FolderShareable(st, ds.MountedOn); err == nil {
			d.Suggest = append(d.Suggest, ds.MountedOn)
		}
	}
	return d
}

// shareLight is a towerui share's light: bad while the files leave it out, or the file of a
// protocol Tower serves lacks it, on while some protocol of it is served, off while none is
// (Tower's SMB or NFS is not up).
func shareLight(r folderRow) (led, words string) {
	switch {
	case r.Flag != "":
		return "bad", "not served: " + r.Flag
	case r.Note != "":
		return "bad", r.Note
	}
	for _, p := range r.Protos {
		if p.Left {
			return "bad", p.Off
		}
	}
	for _, p := range r.Protos {
		if p.Off == "" {
			return "on", "served"
		}
	}
	return "off", r.Protos[0].Off
}

// ownerOption is one entry of an owner select.
type ownerOption struct {
	Value, Label string
	Selected     bool
}

// ownerOptions lists an owner select's entries: the default (nobody in users) first, then the
// accounts with their primary group, then the current owner if it is none of those (a value set
// by hand naming an account Tower lacks), so that saving does not change it unseen. The account
// nobody itself (its own group) is listed only when it is the current owner. probed says the
// accounts were read, so a current owner missing from them is said to be missing.
func ownerOptions(accounts []tower.Account, probed bool, current string) []ownerOption {
	out := []ownerOption{{Value: "", Label: tower.DefaultOwner + ":users (default)", Selected: current == ""}}
	found := current == ""
	for _, a := range accounts {
		if a.Name == tower.DefaultOwner && current != a.Name {
			continue
		}
		out = append(out, ownerOption{Value: a.Name, Label: a.Name + ":" + a.Group, Selected: a.Name == current})
		found = found || a.Name == current
	}
	if !found {
		label := current
		if probed {
			label += " (no such account on Tower)"
		}
		out = append(out, ownerOption{Value: current, Label: label, Selected: true})
	}
	return out
}

func (s *Server) sharesPage(w http.ResponseWriter, r *http.Request) {
	st, _ := s.stateFor(r.Context(), tower.SecShares)
	p := page{Title: "Shares", State: st}
	if st != nil {
		p.Data = buildSharesTab(st, s.towerAddr())
	}
	s.render(w, r, "shares", http.StatusOK, p)
}

// shareFailed is the Fail of a New share or Edit form (mutation.Fail). Refused or failed once
// Tower's state was read, it shows the Shares tab from that state with the error and rt, the form
// as posted, at its top; its Refresh leads to the tab. Refused before the read (an input refused
// before the lock, another action running, Tower unreachable at the read), it goes back to the tab
// with the error, as every action does: there is no state to show the tab from. A share script that
// failed may have changed Tower first, so st is read again then, and a New share whose record is
// there by now is shown as that share's Edit form: as a new one its name is taken.
func (s *Server) shareFailed(w http.ResponseWriter, r *http.Request, st *tower.State, err error, rt shareRetry) {
	if st == nil {
		redirect(w, r, "/shares", "", err.Error())
		return
	}
	var refusal *policy.Refusal
	if !errors.As(err, &refusal) {
		if now, err := s.state(r.Context()); err == nil {
			st = now
		}
		if h := st.HolderOf(rt.Folder); rt.New && h != nil && policy.ShareRecord(st, h.Name, tower.ShareKey(rt.Name)) != nil {
			rt.New, rt.Holder, rt.Key = false, h.Name, tower.ShareKey(rt.Name)
		}
	}
	if !rt.New {
		if rec := policy.ShareRecord(st, rt.Holder, rt.Key); rec != nil {
			rt.Name, rt.Folder = rec.Name(), rec.Folder
		}
	}
	d := buildSharesTab(st, s.towerAddr())
	d.Retry = &rt
	s.render(w, r, "shares", http.StatusOK, page{Title: "Shares", Self: "/shares", Err: err.Error(), State: st, Data: d})
}

// postedShareName is the form's share name, checked for whitespace before anything is decided on it
// (a share's record is space-separated); the policy checks the rest of its shape.
func postedShareName(r *http.Request) (string, error) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		return "", &policy.Refusal{Msg: "enter a name for the share"}
	}
	return name, oneToken("share name", name)
}

// postedShare is the share an Edit or Unshare form is for, by the dataset carrying its record and
// the record's key, each checked for its shape before anything is decided on it, and both as the
// audit line names them.
func postedShare(r *http.Request) (holder, key, target string, err error) {
	holder, key = r.PostFormValue("holder"), r.PostFormValue("key")
	return holder, key, key + " on " + holder, cmp.Or(tower.ValidShareHolder(holder), tower.ValidShareKey(key))
}

// postedFolder is the form's folder, without a trailing slash, checked for its shape before anything
// is decided on it.
func postedFolder(r *http.Request) (string, error) {
	f := strings.TrimSpace(r.PostFormValue("path"))
	if len(f) > 1 {
		f = strings.TrimSuffix(f, "/")
	}
	return f, tower.ValidFolder(f)
}

// folderForm reads a New share or Edit form into a share named name; the caller sets its path.
// SMB is on when smb_on is ticked, with today's fields (access, users, readers, comment, browseable:
// unticked is hidden); NFS when nfs_on is, with clients and nfs_access; owner is both protocols'.
func folderForm(r *http.Request, name string) (tower.FolderShare, error) {
	owner := strings.TrimSpace(r.PostFormValue("owner"))
	if err := oneToken("owner", owner); err != nil {
		return tower.FolderShare{}, err
	}
	s := tower.FolderShare{Name: name, Owner: owner}
	if r.PostFormValue("smb_on") == "1" {
		access := r.PostFormValue("access")
		if err := oneToken("access", access); err != nil {
			return s, err
		}
		s.SMB = &tower.SMBShare{Access: access, Users: listItems(r.PostFormValue("users")), Readers: listItems(r.PostFormValue("readers")),
			Comment: strings.TrimSpace(r.PostFormValue("comment")), Hidden: r.PostFormValue("browseable") == ""}
	}
	if r.PostFormValue("nfs_on") == "1" {
		s.NFS = &tower.NFSShare{Clients: tower.UniqueClients(listItems(r.PostFormValue("clients"))), RW: r.PostFormValue("nfs_access") == "rw"}
	}
	if s.SMB == nil && s.NFS == nil {
		return s, &policy.Refusal{Msg: "turn on SMB, NFS or both"}
	}
	return s, nil
}

// folderMode says what the share script does with the folder's mode as a share goes from prev to
// next (nil: none, before a new share and after an unshare): a writable share keeps the mode it
// finds and makes it 0777; a new read-only one leaves it; one made read-only, or unshared, gets
// the kept mode back (the script drops it when the folder is not there).
func folderMode(prev, next *tower.FolderShare) string {
	switch {
	case next != nil && next.Writable():
		return tower.ModeWritable
	case next != nil && prev == nil:
		return tower.ModeKeep
	}
	return tower.ModeRestore
}

// losing is the share whose SMB clients a change from prev to next (nil: unshared) cuts off: prev
// when it takes access from someone, or changes the owner, as smbd writes a connected client's files
// as the old one; "" when it does neither, as cutting them off breaks off a copy in progress.
func losing(prev, next *tower.FolderShare) string {
	var smb *tower.SMBShare
	if next != nil {
		smb = next.SMB
	}
	if prev.SMB.Narrows(smb) || prev.SMB != nil && next.Owner != prev.Owner {
		return prev.Name
	}
	return ""
}

// ownClients is cutOff, or "" when the share smbd serves under that name is not the one changed: it
// is towerOS's own, or another record's, whose section is the same in the SMB file before the change
// and after it.
func ownClients(st *tower.State, cutOff, before, after string) string {
	if sec := tower.SMBSection(before, cutOff); st.Shares.HasSection(cutOff) || sec != "" && sec == tower.SMBSection(after, cutOff) {
		return ""
	}
	return cutOff
}

// ownerID is an owner's uid:gid, what a folder the script makes is chowned to.
func ownerID(st *tower.State, owner string) string {
	if a := st.Shares.Account(owner); a != nil {
		return fmt.Sprintf("%d:%d", a.UID, a.GID)
	}
	return ""
}

// writeShare applies ch: the share script runs for SMB with the record (ch's holder, key, value
// and folder, the holder's base (st.MountBase), the mode action, create, the owner and the shares
// whose clients are cut off: cutOff, and those the new file gives less of), then for NFS with the
// file alone, each file rendered from st with ch applied and written where st's probe read it (an
// exports file behind the records twice: as recorded, then with ch). A failed SMB run stops there,
// and the NFS file is left to the sweep; an unshare goes on, as its record may be gone, and the row
// to try it again from. back undoes the change when Tower rejects its exports (takeBack), and is not
// used when ch leaves them as they are; nil for an unshare, which nothing undoes. There is no NFS run
// for a share without NFS while the exports file matches the records. note is what the message and
// the audit line add: what the runs warn of, "" for nothing.
func (s *Server) writeShare(r *http.Request, st *tower.State, ch tower.ShareChange, mode string, create bool, owner, cutOff string, back *shareBack) (note string, err error) {
	base := st.MountBase(ch.Holder)
	smb, err := tower.RenderFolderShares(st, "smb", &ch)
	if err != nil {
		return "", err
	}
	smbWas, err := tower.RenderFolderShares(st, "smb", nil)
	if err != nil {
		return "", err
	}
	nfs, err := tower.RenderFolderShares(st, "nfs", &ch)
	if err != nil {
		return "", err
	}
	nfsWas, err := tower.RenderFolderShares(st, "nfs", nil)
	if err != nil {
		return "", err
	}
	if nfs == nfsWas {
		back = nil // the exports have nothing of ch: whatever Tower says of them is not its fault
	}
	// smbd serves the file, which is behind the records when a change could not write it: whoever lost
	// access by that one is cut off too.
	cut := tower.SMBNarrowed(st.Shares.SMBText, smb)
	if own := ownClients(st, cutOff, smbWas, smb); own != "" && !slices.ContainsFunc(cut, func(n string) bool { return strings.EqualFold(n, own) }) {
		cut = append(cut, own)
	}
	ctx, cancel := detached(r, 120*time.Second)
	defer cancel()
	swarn, serr := tower.ShareFolder(ctx, s.opt.Runner, "smb", ch.Holder, ch.Key, ch.Value, st.Shares.Paths.SMB, ch.Folder, base, mode, create, owner, strings.Join(cut, "/"), false, smb)
	if serr != nil && (ch.Value != "" || nothingRan(serr)) {
		return "", serr
	}
	writeNFS := func(back bool, text string) (warn string, err error) {
		return tower.ShareFolder(ctx, s.opt.Runner, "nfs", "", "", "", st.Shares.Paths.NFS, "", "", tower.ModeKeep, false, "", "", back, text)
	}
	// The script tells this change's bad export from another share's by what the file before it
	// draws: one that is behind the records (a bad export it lacks) is brought up to them first, as
	// the sweep would. When the end of that write is not seen, the change stops there: it may still be
	// running, and the sweep writes the file.
	if back != nil && nfsWas != st.Shares.NFSText {
		_, werr := writeNFS(false, nfsWas)
		var unseen *runner.Unseen
		if errors.As(werr, &unseen) {
			return noted(swarn), fmt.Errorf("%s is saved and the SMB file written, but not its exports; the exports file did not match the shares, and putting that right came first: %w", back.Name, werr)
		}
		if werr != nil {
			log.Printf("share exports as recorded: %v", werr)
		}
	}
	// exportfs -ra looks every client name up again, some 10 s for one that nobody answers for: not for
	// a change that has nothing to do with NFS, when the file is right as it is. A share with an NFS
	// part saved as it is has its names looked up again.
	warn := ""
	if v, verr := tower.ParseShare(ch.Value); nfs != nfsWas || nfs != st.Shares.NFSText || verr == nil && v.NFS != nil {
		warn, err = writeNFS(back != nil, nfs)
	}
	var rejected *tower.CmdError // the script's own exit; a busy lock or a lost link is none, and the sweep writes the file
	if back != nil && errors.As(err, &rejected) {
		err = s.takeBack(ctx, st, ch, *back, smbWas, smb, err)
	}
	if ch.Value == "" && (serr != nil || err != nil) {
		return "", s.halfUnshared(st, ch, smb, nfs, swarn, serr, err)
	}
	return noted(swarn) + noted(warn), err
}

// halfUnshared is the error of an unshare that serr kept from writing smb, the SMB file, or nerr nfs,
// the exports: with what each protocol does now, as the row that would show it is gone with the
// record, and what the SMB run warned of. A protocol the share was not served by is left out.
func (s *Server) halfUnshared(st *tower.State, ch tower.ShareChange, smb, nfs, swarn string, serr, nerr error) error {
	name := policy.ShareRecord(st, ch.Holder, ch.Key).Name()
	var unseen *runner.Unseen
	err := cmp.Or(serr, nerr)
	if serr != nil && nerr != nil {
		err = fmt.Errorf("%w; %w", serr, nerr)
	}
	var now []string
	state := func(served bool, proto, does, may, file string, err error) {
		switch {
		case !served:
			return
		case err == nil:
			now = append(now, proto+" has ended")
			return
		case errors.As(err, &unseen):
			does = may
		}
		now = append(now, proto+" "+does+" until "+cond(s.opt.ShareRepair, "the repair sweep", "a share change")+" writes the "+file)
	}
	state(slices.ContainsFunc(tower.SMBNarrowed(st.Shares.SMBText, smb), func(n string) bool { return strings.EqualFold(n, name) }),
		"SMB", "still serves it", "may still serve it", "SMB file", serr)
	exported := func(text string) bool { return strings.Contains("\n"+text, "\n\""+ch.Folder+"\" ") }
	state(exported(st.Shares.NFSText) && !exported(nfs), "NFS", "still exports "+ch.Folder, "may still export "+ch.Folder, "exports file", nerr)
	stands := name + cond(errors.As(serr, &unseen), " may be", " is") + " unshared"
	if len(now) > 0 {
		stands += ": " + strings.Join(now, "; ")
	}
	return fmt.Errorf("%w; %s%s", err, stands, noted(swarn))
}

// nothingRan is true for a share run that changed nothing: another action holds Tower's lock, the
// script refused (its exit 2), or it never got to Tower.
func nothingRan(err error) bool {
	var ce *tower.CmdError
	return errors.Is(err, tower.ErrBusy) || runner.NotRun(err) || errors.As(err, &ce) && ce.Exit == 2
}

// noted is a share run's warning as a message or an audit line adds it, "" for none.
func noted(warn string) string {
	if warn == "" {
		return ""
	}
	return "; " + warn
}

// shareBack is what puts a share back as it was: its value before the change ("" for a new one),
// the mode action and the share whose clients are cut off, both for the way back.
type shareBack struct{ Name, Value, Mode, CutOff string }

// takeBack undoes ch, whose exports Tower rejected with err: with its record left, every render
// after it would carry the same exports, whatever share it is for. The share script puts the
// exports file back itself; its SMB run does the rest, from smb, the SMB file with ch, to smbWas.
func (s *Server) takeBack(ctx context.Context, st *tower.State, ch tower.ShareChange, back shareBack, smbWas, smb string, err error) error {
	warn, rerr := tower.ShareFolder(ctx, s.opt.Runner, "smb", ch.Holder, ch.Key, back.Value, st.Shares.Paths.SMB, ch.Folder, st.MountBase(ch.Holder), back.Mode, false, "",
		ownClients(st, back.CutOff, smb, smbWas), false, smbWas)
	var unseen *runner.Unseen
	switch {
	case errors.As(rerr, &unseen): // it may be back
		return fmt.Errorf("%w; putting %s back as it was: %w", err, back.Name, rerr)
	case rerr != nil:
		return fmt.Errorf("%w; putting %s back as it was failed too: %w", err, back.Name, rerr)
	case back.Value == "":
		return fmt.Errorf("%w; %s is not shared: its record is taken back, and %s stays%s", err, back.Name, ch.Folder, cmp.Or(noted(warn), ", with the mode it had"))
	}
	return fmt.Errorf("%w; %s is as it was before%s", err, back.Name, cmp.Or(noted(warn), ", its folder's mode too"))
}

// shareNew shares a folder under a new name; the folder is made, as the owner, when it is missing.
func (s *Server) shareNew(w http.ResponseWriter, r *http.Request) {
	const back = "/shares"
	name, nerr := postedShareName(r)
	folder, err := postedFolder(r)
	if nerr != nil {
		err = nerr
	}
	if err != nil {
		s.refuseInput(w, r, back, "share-new", name+" "+folder, err)
		return
	}
	share, pre := folderForm(r, name)
	fail := func(st *tower.State, err error) {
		s.shareFailed(w, r, st, err, shareRetry{New: true, Name: name, Folder: folder, Form: formOf(&share)})
	}
	s.mutate(w, r, mutation{Back: back, Action: "share-new", Target: name + " " + folder, Pre: pre, Fail: fail}, func(m *mutation, st *tower.State) (outcome, error) {
		share.Path = "."
		h := st.HolderOf(folder)
		if h != nil {
			share.Path = policy.RelFolder(h.MountedOn, folder)
		}
		value := share.String()
		m.Target += " [" + value + "]"
		if err := policy.CanShareNew(st, name, folder, value); err != nil {
			return outcome{}, err
		}
		note, err := s.writeShare(r, st, tower.ShareChange{Holder: h.Name, Key: tower.ShareKey(name), Value: value, Folder: folder},
			folderMode(nil, &share), true, ownerID(st, share.Owner), "", &shareBack{name, "", folderMode(&share, nil), losing(&share, nil)})
		m.Target += note
		return outcome{Msg: name + " shared: " + folder + note}, err
	})
}

// shareEdit changes a share's settings; its name and folder stay (decision 1). Saving recreates a
// folder that went missing.
func (s *Server) shareEdit(w http.ResponseWriter, r *http.Request) {
	const back = "/shares"
	holder, key, target, err := postedShare(r)
	if err != nil {
		s.refuseInput(w, r, back, "share-edit", target, err)
		return
	}
	share, pre := folderForm(r, key)
	fail := func(st *tower.State, err error) {
		s.shareFailed(w, r, st, err, shareRetry{Name: share.Name, Holder: holder, Key: key, Form: formOf(&share)})
	}
	s.mutate(w, r, mutation{Back: back, Action: "share-edit", Target: target, Pre: pre, Fail: fail}, func(m *mutation, st *tower.State) (outcome, error) {
		// The name and path are the record's; with no readable record the value stays empty and the
		// policy says why.
		value := ""
		rec := policy.ShareRecord(st, holder, key)
		var cur tower.FolderShare
		if rec != nil {
			if c, err := tower.ParseShare(rec.Value); err == nil {
				cur = c
				share.Name, share.Path = c.Name, c.Path
				value = share.String()
				m.Target += " [" + value + "]"
			}
		}
		if err := policy.CanShareEdit(st, holder, key, value); err != nil {
			return outcome{}, err
		}
		note, err := s.writeShare(r, st, tower.ShareChange{Holder: rec.Holder, Key: rec.Key, Value: value, Folder: rec.Folder},
			folderMode(&cur, &share), true, ownerID(st, share.Owner), losing(&cur, &share), &shareBack{cur.Name, rec.Value, folderMode(&share, &cur), losing(&share, &cur)})
		m.Target += note
		return outcome{Msg: cur.Name + " saved" + note}, err
	})
}

// shareUnshare takes a share away: its record and its lines in the files. The folder and its files
// stay; the folder gets back its mode from before a writable share made it 0777, unless the share
// script cannot reach it (keptModeLost), when the kept mode is dropped, as the audit line says.
func (s *Server) shareUnshare(w http.ResponseWriter, r *http.Request) {
	const back = "/shares"
	holder, key, target, err := postedShare(r)
	if err != nil {
		s.refuseInput(w, r, back, "unshare", target, err)
		return
	}
	s.mutate(w, r, mutation{Back: back, Action: "unshare", Target: target}, func(m *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanUnshareFolder(st, holder, key); err != nil {
			return outcome{}, err
		}
		rec := policy.ShareRecord(st, holder, key)
		// an unreadable share may have been served before it became so, under its key's name
		folder, mode, okMsg, cutOff := rec.Folder, tower.ModeRestore, "", rec.Key
		if cur, err := tower.ParseShare(rec.Value); err == nil {
			cutOff = losing(&cur, nil)
			okMsg = cur.Name + " unshared; " + cond(folder == "", "its folder and", folder+" and its") + " files stay"
		} else {
			// Nothing is known of an unreadable share's folder: its holder's top stands in for the
			// script's checks, and no mode is touched.
			folder, mode, okMsg = st.MountBase(rec.Holder), tower.ModeKeep, rec.Key+" unshared"
		}
		if why := keptModeLost(st, rec); why != "" {
			m.Target += " (kept mode " + rec.Mode + " dropped: " + why + ")"
			okMsg += "; its mode from before (" + rec.Mode + ") is not put back: " + why
		}
		note, err := s.writeShare(r, st, tower.ShareChange{Holder: rec.Holder, Key: rec.Key, Folder: folder}, mode, false, "", cutOff, nil)
		m.Target += note
		return outcome{Msg: okMsg + note}, err
	})
}

// keptModeLost says why an unshare cannot put rec's kept mode back, "" when it can or none is kept.
// The share script restores it only on the folder itself, reached from its holder's mount point
// with no symlink or mount on the way, and drops it otherwise (final review M2, M5): for an
// unreadable record (its folder is unknown, the mode is not restored), a holder that is not
// mounted, a folder on another dataset now, or one that is missing. A folder that contains another
// dataset is still reached, so its mode comes back.
func keptModeLost(st *tower.State, rec *tower.ShareRecord) string {
	if rec.Mode == "" {
		return ""
	}
	switch st.ShareFlag(*rec) {
	case tower.FlagUnreadable:
		return "the record is unreadable"
	case tower.FlagNotMounted:
		return rec.Holder + " is not mounted"
	case tower.FlagMoved:
		return "another dataset is mounted on the way to the folder"
	case tower.FlagMissing:
		return "the folder is missing"
	}
	return ""
}
