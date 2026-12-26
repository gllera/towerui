package tower

import (
	"fmt"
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

// SMBSection is the share name's section of a rendered SMB file, "" when it has none. smbd tells
// names apart without case.
func SMBSection(text, name string) string {
	for _, sec := range strings.Split("\n"+text, "\n[")[1:] {
		if n, _, _ := strings.Cut(sec, "]"); strings.EqualFold(n, name) {
			return strings.TrimSuffix(sec, "\n")
		}
	}
	return ""
}

// RenderFolderShares renders the file for proto ("smb" or "nfs") from the recorded folder shares,
// with ch applied when it is not nil (nil renders as recorded, for the repair). Left out: a record
// with a ShareFlag, an owner Tower lacks and, for SMB, a name an earlier key or a section of
// towerOS's own smb.conf already took (final review M4); the policy keeps these from being set,
// this keeps one set by hand, or a section the image gained since, from breaking the file. st is
// not changed.
func RenderFolderShares(st *State, proto string, ch *ShareChange) (string, error) {
	if proto != "smb" && proto != "nfs" {
		return "", fmt.Errorf("unknown share protocol %q", proto)
	}
	recs := slices.Clone(st.Shares.Records)
	if ch != nil {
		i := slices.IndexFunc(recs, func(r ShareRecord) bool { return r.Holder == ch.Holder && r.Key == ch.Key })
		switch ch.Value {
		case "":
			if i >= 0 {
				recs = slices.Delete(recs, i, i+1)
			}
		default:
			if _, err := ParseShare(ch.Value); err != nil {
				return "", err
			}
			if i < 0 {
				recs = append(recs, ShareRecord{Holder: ch.Holder, Key: ch.Key})
				i = len(recs) - 1
			}
			recs[i].Value, recs[i].Folder, recs[i].Missing = ch.Value, ch.Folder, false
		}
		sortRecords(recs)
	}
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
	return b.String(), nil
}
