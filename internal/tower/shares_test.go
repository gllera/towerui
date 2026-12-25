package tower_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// The SMB part of a share's value: each case of the first design's towerui:smb grammar, its
// access= written smb=.
func TestParseShareSMB(t *testing.T) {
	for _, c := range []struct {
		in          string
		name, owner string
		want        tower.SMBShare
	}{
		{"name=tank smb=guest-rw", "tank", "", tower.SMBShare{Access: "guest-rw"}},
		{"name=tank smb=guest-ro users=studio", "tank", "", tower.SMBShare{Access: "guest-ro", Users: []string{"studio"}}},
		{"name=tank smb=users users=studio;bob", "tank", "", tower.SMBShare{Access: "users", Users: []string{"studio", "bob"}}},
		{"smb=guest-ro  name=x.y_z-1 ", "x.y_z-1", "", tower.SMBShare{Access: "guest-ro"}},
		// Readers go with smb=users, with or without writers.
		{"name=tank smb=users users=studio readers=anne;bob", "tank", "", tower.SMBShare{Access: "users", Users: []string{"studio"}, Readers: []string{"anne", "bob"}}},
		{"name=tank smb=users readers=anne", "tank", "", tower.SMBShare{Access: "users", Readers: []string{"anne"}}},
		// The comment travels query-escaped (the value is space-separated tokens) and reads back plain.
		{"name=tank smb=guest-rw comment=Family+photos+(2026),+v1.0_a-b", "tank", "", tower.SMBShare{Access: "guest-rw", Comment: "Family photos (2026), v1.0_a-b"}},
		{"name=tank smb=guest-rw comment=Films%20here", "tank", "", tower.SMBShare{Access: "guest-rw", Comment: "Films here"}},
		{"name=tank smb=guest-rw browseable=no", "tank", "", tower.SMBShare{Access: "guest-rw", Hidden: true}},
		{"name=tank smb=guest-rw browseable=yes", "tank", "", tower.SMBShare{Access: "guest-rw"}},
		{"name=tank smb=guest-rw owner=studio", "tank", "studio", tower.SMBShare{Access: "guest-rw"}},
		{"owner=studio browseable=no comment=x readers=anne users=bob smb=users name=t", "t", "studio",
			tower.SMBShare{Access: "users", Users: []string{"bob"}, Readers: []string{"anne"}, Comment: "x", Hidden: true}},
	} {
		got, err := tower.ParseShare(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if want := (tower.FolderShare{Name: c.name, Path: ".", Owner: c.owner, SMB: &c.want}); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %+v smb %+v want %+v", c.in, got, got.SMB, c.want)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"", "name is missing"},
		{"smb=guest-rw", "name is missing"},
		{"name=tank", "smb or nfs is needed"},
		{"name=global smb=guest-rw", "reserved"},
		{"name=Homes smb=guest-rw", "reserved"},
		{"name=-x smb=guest-rw", "share name"},
		{"name=a\tb smb=guest-rw", "key=value"},
		{"name=tank smb=rw", `smb "rw": guest-rw, guest-ro or users`},
		{"name=tank smb=users", "smb=users needs at least one user"},
		{"name=tank smb=users users=Bad", "user"},
		{"name=tank smb=guest-rw color=red", "unknown key"},
		{"name=tank smb=guest-rw name=again", "twice"},
		{"name=tank smb=guest-rw junk", "key=value"},
		{"name=tank smb=users readers=Bad", "user"},
		{"name=tank smb=guest-ro readers=anne", "readers only go with smb=users"},
		{"name=tank smb=guest-rw readers=anne", "readers only go with smb=users"},
		{"name=tank smb=guest-rw comment=%zz", "comment"},
		{"name=tank smb=guest-rw comment=+leading", "comment"},
		{"name=tank smb=guest-rw comment=semi;colon", "comment"},
		{"name=tank smb=guest-rw comment=a%0Ab", "comment"},
		{"name=tank smb=guest-rw comment=" + strings.Repeat("x", 65), "comment"},
		{"name=tank smb=guest-rw browseable=maybe", "browseable"},
		{"name=tank smb=guest-rw owner=Root", "owner"},
		{"name=tank smb=guest-rw owner=a;b", "owner"},
	} {
		if _, err := tower.ParseShare(c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err %v, want %q", c.in, err, c.want)
		}
	}
	if _, err := tower.ParseShare("name=tank smb=guest-rw comment=" + strings.Repeat("x", 64)); err != nil {
		t.Errorf("a 64-character comment: %v", err)
	}
	for _, c := range []struct {
		s    tower.SMBShare
		want bool
	}{
		{tower.SMBShare{Access: "guest-ro"}, false},
		{tower.SMBShare{Access: "guest-ro", Users: []string{"studio"}}, true},
		{tower.SMBShare{Access: "guest-rw"}, true},
		{tower.SMBShare{Access: "users", Users: []string{"studio"}}, true},
		{tower.SMBShare{Access: "users", Users: []string{"studio"}, Readers: []string{"anne"}}, true},
		{tower.SMBShare{Access: "users", Readers: []string{"anne"}}, false}, // read only = yes, no write list
	} {
		if c.s.Writable() != c.want {
			t.Errorf("Writable(%+v) = %v, want %v", c.s, !c.want, c.want)
		}
	}
}

// The NFS part of a share's value: each case of the first design's towerui:nfs grammar, its
// access= written nfs= (which has no default: no nfs= is no NFS).
func TestParseShareNFS(t *testing.T) {
	for _, c := range []struct {
		in    string
		owner string
		want  tower.NFSShare
	}{
		{"name=tank nfs=rw clients=192.0.2.0/24", "", tower.NFSShare{Clients: []string{"192.0.2.0/24"}, RW: true}},
		{"name=tank nfs=ro clients=192.0.2.3;client.lan;*", "", tower.NFSShare{Clients: []string{"192.0.2.3", "client.lan", "*"}}},
		{"name=tank nfs=ro clients=10.0.0.1", "", tower.NFSShare{Clients: []string{"10.0.0.1"}}},
		// exports(5) wildcards in a hostname; an owner.
		{"name=tank nfs=rw clients=*.lan;pc-?.home owner=studio", "studio", tower.NFSShare{Clients: []string{"*.lan", "pc-?.home"}, RW: true}},
		{"owner=studio name=tank nfs=ro clients=*", "studio", tower.NFSShare{Clients: []string{"*"}}},
	} {
		got, err := tower.ParseShare(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if want := (tower.FolderShare{Name: "tank", Path: ".", Owner: c.owner, NFS: &c.want}); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %+v nfs %+v want %+v", c.in, got, got.NFS, c.want)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"name=tank nfs=ro", "clients is missing"},
		{"name=tank nfs=rw", "clients is missing"},
		{"name=tank nfs=rw clients=", "clients is missing"},
		{"name=tank nfs=ro clients=192.0.2.0/33", "client"},
		{"name=tank nfs=ro clients=256.1.1.1", "client"},
		{"name=tank nfs=ro clients=a(b)", "client"},
		{"name=tank nfs=ro clients=-host", "client"},
		{"name=tank nfs=rwx clients=1.2.3.4", `nfs "rwx": ro or rw`},
		{"name=tank nfs=ro clients=1.2.3.4 root=keep", "unknown key"},
		{"name=tank nfs=ro clients=.lan", "client"},
		{"name=tank nfs=ro clients=a*(rw)", "client"},
		{"name=tank nfs=ro clients=1.2.3.4 owner=Studio", "owner"},
	} {
		if _, err := tower.ParseShare(c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err %v, want %q", c.in, err, c.want)
		}
	}
}

func TestParseShareProbe(t *testing.T) {
	var sh tower.Shares
	if err := tower.ParseShareProbe([]byte(towertest.ShareProbeOut), &sh); err != nil {
		t.Fatal(err)
	}
	if !sh.SMBIncluded || sh.NFSServer || strings.Join(sh.Sections, ",") != "global,studio" || strings.Join(sh.Users, ",") != "studio" {
		t.Fatalf("%+v", sh)
	}
	if !strings.HasPrefix(sh.SMBText, "# towerui") || !strings.Contains(sh.SMBText, "[tank]") || !strings.HasPrefix(sh.NFSText, "# towerui") {
		t.Fatalf("texts: %q / %q", sh.SMBText, sh.NFSText)
	}
	if strings.Join(sh.ImageUsers, ",") != "studio" {
		t.Fatalf("image users %v", sh.ImageUsers)
	}
	wantAccts := []tower.Account{{Name: "studio", UID: 1002, GID: 100, Group: "users"}, {Name: "nobody", UID: 65534, GID: 65534, Group: "nobody"}}
	if !reflect.DeepEqual(sh.Accounts, wantAccts) {
		t.Fatalf("accounts %+v", sh.Accounts)
	}
	// Account: "" is the default owner, nobody in users (65534:100), not the account nobody's own
	// primary group; a name Tower lacks is nil.
	if a := sh.Account(""); a == nil || *a != (tower.Account{Name: "nobody", UID: 65534, GID: 100, Group: "users"}) {
		t.Fatalf("default owner %+v", a)
	}
	if a := sh.Account("studio"); a == nil || a.UID != 1002 || a.Group != "users" {
		t.Fatalf("studio %+v", a)
	}
	if a := sh.Account("bob"); a != nil {
		t.Fatalf("an account Tower lacks: %+v", a)
	}
	for _, bad := range []string{"account=studio:1002:100\n", "account=studio:x:100:users\n", "account=studio:1002:y:users\n", "account=Bad:1002:100:users\n"} {
		if err := tower.ParseShareProbe([]byte(bad+"== smb\n== nfs\n"), &tower.Shares{}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// A re-parse into the same Shares replaces the lists rather than appending to them.
	if err := tower.ParseShareProbe([]byte(towertest.ShareProbeOut), &sh); err != nil || len(sh.Accounts) != 2 || len(sh.ImageUsers) != 1 || len(sh.Users) != 1 {
		t.Fatalf("re-parse: %v %+v", err, sh)
	}
	if err := tower.ParseShareProbe([]byte("smb-include=1\n"), &sh); err == nil {
		t.Error("a probe without the file markers was accepted")
	}
	// Empty files are "" rather than a stray newline, so a render of nothing compares equal.
	sh = tower.Shares{}
	if err := tower.ParseShareProbe([]byte("smb-include=0\nnfs=0\n== smb\n== nfs\n"), &sh); err != nil || sh.SMBText != "" || sh.NFSText != "" || sh.SMBIncluded {
		t.Fatalf("%v %+v", err, sh)
	}
}

// Which changes of a share's SMB part take something from someone who has it now.
func TestSMBShareNarrows(t *testing.T) {
	smb := func(v string) *tower.SMBShare {
		if v == "" {
			return nil
		}
		s, err := tower.ParseShare("name=x " + v)
		if err != nil {
			t.Fatal(err)
		}
		return s.SMB
	}
	for _, c := range []struct {
		from, to string
		want     bool
	}{
		{"smb=guest-rw", "", true},
		{"smb=guest-rw", "smb=guest-ro", true},
		{"smb=guest-rw", "smb=guest-ro users=anne", true},
		{"smb=guest-rw", "smb=users users=anne", true},
		{"smb=guest-ro", "smb=users users=anne", true},
		{"smb=guest-ro users=anne", "smb=guest-ro", true},
		{"smb=guest-ro users=anne", "smb=users users=anne", true},
		{"smb=users users=anne;bob", "smb=users users=anne", true},
		{"smb=users users=anne;bob", "smb=users users=anne readers=bob", true},
		{"smb=users users=anne readers=bob", "smb=users users=anne", true},
		{"smb=users users=anne", "smb=guest-ro", true}, // anne wrote
		{"", "smb=guest-ro", false},
		{"", "", false},
		{"smb=guest-rw", "smb=guest-rw comment=x browseable=no", false},
		{"smb=guest-ro", "smb=guest-rw", false},
		{"smb=guest-ro", "smb=guest-ro users=anne", false},
		{"smb=guest-ro users=anne", "smb=guest-rw", false},
		{"smb=users users=anne", "smb=users users=bob;anne readers=eve", false},
		{"smb=users readers=bob", "smb=users users=bob", false},
		{"smb=users readers=bob", "smb=guest-ro", false},
		{"smb=users users=anne readers=bob", "smb=guest-ro users=anne", false},
		{"smb=guest-rw users=anne", "smb=guest-rw", false}, // guest-rw's users say nothing more
	} {
		if got := smb(c.from).Narrows(smb(c.to)); got != c.want {
			t.Errorf("%q to %q: %v, want %v", c.from, c.to, got, c.want)
		}
	}
}
