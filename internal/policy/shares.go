package policy

import (
	"slices"

	"github.com/gllera/towerui/internal/tower"
)

// UnderSys is true for nvme/sys and everything below it: towerOS's own state datasets.
func UnderSys(ds string) bool { return tower.Within(ds, "nvme/sys") }

// SMBServed says why Tower cannot serve towerui's SMB shares, or nil: towerOS's smb.conf does not
// include the SMB file this state's probe looked for.
func SMBServed(st *tower.State) error {
	if !st.Shares.SMBIncluded {
		return refuse("not served: towerOS's smb.conf does not include %s", st.Shares.Paths.SMB)
	}
	return nil
}

// NFSServed says why Tower cannot serve NFS, or nil.
func NFSServed(st *tower.State) error {
	switch {
	case !st.Shares.NFSTools:
		return refuse("not installed on Tower (nfs-utils): no NFS server")
	case !st.Shares.NFSServer:
		return refuse("not running on Tower (nfsd is not up)")
	}
	return nil
}

// CanRepairShares checks the repair sweep's rewrite of proto's file ("smb" or "nfs") from the
// folder shares' records: the datasets, the mounts and the shares were read completely (without
// the mounts every folder share would read as on another dataset now, and the render would drop
// them all), and Tower serves proto.
//
// README: [SH-16, SH-15] the repair sweep rewrites a file only for a protocol Tower can serve, and
// never on an incomplete read.
func CanRepairShares(st *tower.State, proto string) error {
	if err := partial(st, false, "datasets", "mounts", "shares"); err != nil {
		return err
	}
	switch proto {
	case "smb":
		return SMBServed(st)
	case "nfs":
		return NFSServed(st)
	}
	return refuse("no share protocol %q", proto)
}

// ownerOnTower refuses an owner Tower has no account for ("" is the default, nobody:users): the
// renderer would leave such a share out of the file.
func ownerOnTower(st *tower.State, owner string) error {
	if st.Shares.Account(owner) == nil {
		return refuse("no account %q on Tower (an owner is a login account, uid 1000 or above, or nobody)", owner)
	}
	return nil
}

// CanSetSambaPassword checks setting user's Samba password, adding the passdb entry when it has
// none: user is a login account on Tower (uid 1000 or above). nobody is the guests' identity and
// never gets one.
//
// README: [SH-14] a Samba password is never set for nobody (the guests' account), and is set only
// for a Tower login account.
func CanSetSambaPassword(st *tower.State, user string) error {
	if err := partial(st, false, "shares"); err != nil {
		return err
	}
	if user == tower.DefaultOwner {
		return refuse("nobody is the guests' account; it gets no Samba password")
	}
	if user == "" || st.Shares.Account(user) == nil {
		return refuse("no account %q on Tower (a Samba user is a login account, uid 1000 or above)", user)
	}
	return nil
}

// CanRemoveSambaUser checks deleting user's passdb entry: it is not nobody (the guests' account,
// which towerui neither sets nor removes, as the page never lists it), it has one, towerOS's own
// smb.conf does not name it (the image's share would lose a member), and no folder share names it.
//
// README: [SH-14] a Samba password is never removed for nobody, for towerOS's own users (those
// its smb.conf names) or for anyone a share's users or readers name. (A name outside the account
// shape is the handler's refusal.)
func CanRemoveSambaUser(st *tower.State, user string) error {
	if err := partial(st, false, "shares"); err != nil {
		return err
	}
	if user == tower.DefaultOwner {
		return refuse("nobody is the guests' account; its Samba entry is not changed here")
	}
	if !st.Shares.HasUser(user) {
		return refuse("%q has no Samba password on Tower (pdbedit -L)", user)
	}
	if slices.Contains(st.Shares.ImageUsers, user) {
		return refuse("%s is named in towerOS's own smb.conf; it is not removed here", user)
	}
	for _, r := range st.Shares.Records { // sorted by key
		f, err := tower.ParseShare(r.Value)
		if err != nil || f.SMB == nil { // unreadable (not served) or NFS only: it holds nobody
			continue
		}
		if slices.Contains(f.SMB.Users, user) || slices.Contains(f.SMB.Readers, user) {
			return refuse("share %s names %s; take %s out of it first", f.Name, user, user)
		}
	}
	return nil
}
