package tower

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// foldersScript prints, for each folder given after the mount point of the dataset its share is
// recorded on, "dir <folder>" when the folder is that mount point or below it and every component
// from the mount point down, the mount point included, is a directory and not a symlink, else
// "missing <folder>": a symlink anywhere below the mount point makes the folder missing, not only
// one in its last component (final review I1). The paths are absolute on Tower, looked up under
// $TOWERUI_R; every expansion is quoted, a folder may hold spaces.
const foldersScript = `R=${TOWERUI_R:-}
oldifs=$IFS
while [ $# -ge 2 ]; do
	base=$1 f=$2
	shift 2
	v=missing
	case "$f" in "$base"|"$base"/*)
		if [ -d "$R$base" ] && [ ! -L "$R$base" ]; then
			v=dir cur=$base
			set -f
			IFS=/
			for c in ${f#"$base"}; do
				IFS=$oldifs
				if [ -n "$c" ]; then
					cur=$cur/$c
					if [ -L "$R$cur" ] || [ ! -d "$R$cur" ]; then v=missing; fi
				fi
				IFS=/
			done
			IFS=$oldifs
			set +f
		fi ;;
	esac
	echo "$v $f"
done
exit 0
`

// FolderAt is a share's folder and the mount point of the dataset its record is on (its holder),
// where the folders round starts its walk.
type FolderAt struct{ Base, Folder string }

// ArgvFolders asks Tower which of folders exist as directories now, each reached from its base
// without a symlink; ParseFolders reads the answer.
func ArgvFolders(folders []FolderAt) []string {
	argv := []string{"sh", "-c", foldersScript, "towerui-folders"}
	for _, f := range folders {
		argv = append(argv, f.Base, f.Folder)
	}
	return argv
}

// ParseFolders parses ArgvFolders' output into folder → present.
func ParseFolders(b []byte) (map[string]bool, error) {
	out := map[string]bool{}
	for _, line := range lines(b) {
		verdict, folder, ok := strings.Cut(line, " ")
		if !ok || (verdict != "dir" && verdict != "missing") {
			return nil, fmt.Errorf("folders: %q", line)
		}
		out[folder] = verdict == "dir"
	}
	return out, nil
}

// ShareChange is the one share a render replaces: the property <Key> on Holder takes Value ("" removes
// the share), the folder being Folder. A key not yet recorded is added with Folder taken as present,
// since the script creates it.
type ShareChange struct{ Holder, Key, Value, Folder string }

// reShareBlock matches one share in a rendered file, as renderSMB and renderNFS write one: its name
// ("" in the exports) and its folder are the groups.
var reShareBlock = map[string]*regexp.Regexp{
	"smb": regexp.MustCompile(`(?m)^\[([^\]\n]+)\]\n\tpath = (.*)\n(?:\t.*\n)*`),
	"nfs": regexp.MustCompile(`(?m)^()"([^"\n]*)" .*\n`),
}

// SMBSection is the share name's section of a rendered SMB file, "" when it has none. smbd tells
// names apart without case.
func SMBSection(text, name string) string {
	for _, m := range reShareBlock["smb"].FindAllStringSubmatch(text, -1) {
		if strings.EqualFold(m[1], name) {
			return m[0]
		}
	}
	return ""
}

// reSMBAnySection matches a section of the SMB file as a person may have written it too: its name and
// its lines are the groups.
var reSMBAnySection = regexp.MustCompile(`(?m)^[ \t]*\[([^\]\n]+)\].*\n((?:[ \t]*[^\[\s].*\n|[ \t]*\n)*)`)

// SMBNarrowed names the sections of the SMB file on Tower, which smbd serves, that after, the render
// with ch applied, gives less of: read or written by fewer people, on another folder, as another
// owner, or gone. smbd goes on serving their clients as the file had it. One that is gone while its
// record stands (its folder is away for a moment, its owner's account missing) goes by what the
// record gives: nobody lost access, and cutting its clients off would break off a copy in progress.
func SMBNarrowed(st *State, ch *ShareChange, after string) []string {
	recs := withChange(st.Shares.Records, ch)
	var out []string
	for _, m := range reSMBAnySection.FindAllStringSubmatch(st.Shares.SMBText+"\n", -1) {
		was, wasFor, known := readSMB(m[2])
		now := []string{SMBSection(after, m[1])}
		if now[0] == "" {
			now = st.recordedSections(recs, m[1], wasFor[2])
		}
		if !slices.ContainsFunc(now, func(section string) bool {
			is := reSMBAnySection.FindStringSubmatch(section)
			now, nowFor, _ := readSMB(is[2])
			return (m[2] == is[2] || known) && wasFor == nowFor && !was.Narrows(&now)
		}) {
			out = append(out, m[1])
		}
	}
	return out
}

// recordedSections renders the SMB share that each of recs has under name, also one that is left out
// of the file. group stands for the group of an owner Tower lacks.
func (st *State) recordedSections(recs []ShareRecord, name, group string) []string {
	var out []string
	for _, r := range recs {
		s, err := ParseShare(r.Value)
		if err != nil || s.SMB == nil || !strings.EqualFold(s.Name, name) {
			continue
		}
		acct := st.Shares.Account(s.Owner)
		if acct == nil {
			acct = &Account{Name: s.Owner, Group: group}
		}
		var b strings.Builder
		renderSMB(&b, s.Name, r.Folder, *s.SMB, acct)
		out = append(out, b.String())
	}
	return out
}

// readSMB reads the lines renderSMB wrote for a share back: who has access, and the folder, the user
// and the group the access is to. known is false when there is a line renderSMB does not write,
// which may give more than the rest says.
func readSMB(lines string) (s SMBShare, what [3]string, known bool) {
	known = true
	opt := map[string]string{}
	for line := range strings.Lines(lines) {
		k, v, _ := strings.Cut(line, "=")
		switch k = strings.TrimSpace(k); k {
		case "path", "comment", "browseable", "force user", "force group", "guest ok", "read only", "valid users", "write list":
			opt[k] = strings.TrimSpace(v)
		default:
			known = known && (k == "" || k[0] == '#' || k[0] == ';')
		}
	}
	s.Users, s.Readers = strings.Fields(opt["write list"]), strings.Fields(opt["valid users"])
	switch {
	case opt["guest ok"] != "yes":
		s.Access = "users"
		if opt["read only"] == "no" { // every member writes, and no write list says so
			s.Users = s.Readers
		}
	case opt["read only"] == "no":
		s.Access = "guest-rw"
	default:
		s.Access = "guest-ro"
	}
	return s, [3]string{opt["path"], opt["force user"], opt["force group"]}, known
}

// poolToCome is true for a folder on a pool that has no filesystem mounted, and imported when the
// pool's datasets, and so its records, are read all the same. towerOS imports hdd in the background
// of a boot, then mounts it.
func (st *State) poolToCome(folder string) (toCome, imported bool) {
	for _, pool := range []string{"nvme", "hdd"} {
		if top := "/mnt/" + pool; Within(folder, top) {
			return !slices.ContainsFunc(st.Datasets, func(d Dataset) bool { return Within(d.MountedOn, top) }), st.Dataset(pool) != nil
		}
	}
	return false, false
}

// AwaitedShare is the folder of the share that the SMB file has under name on a pool that is not
// imported yet, "" when it has none: its record cannot be read, and is back with the pool.
func (st *State) AwaitedShare(name string) string {
	for _, m := range reShareBlock["smb"].FindAllStringSubmatch(st.Shares.SMBText, -1) {
		if toCome, imported := st.poolToCome(m[2]); toCome && !imported && strings.EqualFold(m[1], name) {
			return m[2]
		}
	}
	return ""
}

// recorded is true when one of recs has a share for proto on folder, under name for SMB.
func recorded(recs []ShareRecord, proto, name, folder string) bool {
	return slices.ContainsFunc(recs, func(r ShareRecord) bool {
		s, err := ParseShare(r.Value)
		return err == nil && r.Folder == folder && (proto == "nfs" && s.NFS != nil || proto == "smb" && s.SMB != nil && strings.EqualFold(s.Name, name))
	})
}

// withChange is recs with ch applied, when it is not nil: a copy, in the order they are rendered.
func withChange(recs []ShareRecord, ch *ShareChange) []ShareRecord {
	recs = slices.Clone(recs)
	if ch == nil {
		return recs
	}
	i := slices.IndexFunc(recs, func(r ShareRecord) bool { return r.Holder == ch.Holder && r.Key == ch.Key })
	switch {
	case ch.Value != "":
		if i < 0 {
			recs = append(recs, ShareRecord{Holder: ch.Holder, Key: ch.Key})
			i = len(recs) - 1
		}
		recs[i].Value, recs[i].Folder, recs[i].Missing = ch.Value, ch.Folder, false
	case i >= 0:
		recs = slices.Delete(recs, i, i+1)
	}
	sortRecords(recs)
	return recs
}

// RenderFolderShares renders the file for proto ("smb" or "nfs") from the recorded folder shares,
// with ch applied when it is not nil (nil renders as recorded, for the repair). Left out: a record
// with a ShareFlag, an owner Tower lacks and, for SMB, a name an earlier key or a section of
// towerOS's own smb.conf already took (final review M4); the policy keeps these from being set,
// this keeps one set by hand, or a section the image gained since, from breaking the file. st is
// not changed.
//
// The shares of a pool that is still to come (poolToCome) are taken over from the file as it is on
// Tower: a render without them would drop them from the file Samba is about to start with. Not one
// that is known to be gone, its pool being imported and no record having it, nor one whose name is
// another's now.
func RenderFolderShares(st *State, proto string, ch *ShareChange) (string, error) {
	if proto != "smb" && proto != "nfs" {
		return "", fmt.Errorf("unknown share protocol %q", proto)
	}
	if ch != nil && ch.Value != "" {
		if _, err := ParseShare(ch.Value); err != nil {
			return "", err
		}
	}
	recs := withChange(st.Shares.Records, ch)
	var b strings.Builder
	b.WriteString(fileHeader)
	taken := map[string]bool{}
	for _, r := range recs {
		if st.ShareFlag(r) != "" {
			continue
		}
		s, err := ParseShare(r.Value)
		if err != nil {
			continue
		}
		acct := st.Shares.Account(s.Owner)
		if acct == nil {
			continue
		}
		if proto == "smb" {
			if s.SMB == nil || taken[strings.ToLower(s.Name)] || st.Shares.HasSection(s.Name) {
				continue
			}
			taken[strings.ToLower(s.Name)] = true
			renderSMB(&b, s.Name, r.Folder, *s.SMB, acct)
		} else if s.NFS != nil {
			renderNFS(&b, `"`+r.Folder+`"`, *s.NFS, acct)
		}
	}
	have, re, n := st.Shares.Text(proto), reShareBlock[proto], b.Len()
	for _, m := range re.FindAllStringSubmatch(have, -1) {
		toCome, imported := st.poolToCome(m[2])
		if !toCome || imported && !recorded(recs, proto, m[1], m[2]) || taken[strings.ToLower(m[1])] || st.Shares.HasSection(m[1]) {
			continue
		}
		b.WriteString(m[0])
	}
	// the same shares in another order are no change: the sweep would write them for nothing
	if b.Len() > n && b.Len() == len(have) &&
		!slices.ContainsFunc(re.FindAllString(b.String(), -1), func(share string) bool { return !strings.Contains(have, share) }) {
		return have, nil
	}
	return b.String(), nil
}
