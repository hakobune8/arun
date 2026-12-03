package protectedfs_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"golang.org/x/sys/windows"
)

func TestWindowsProtectionUsesAccessRights(t *testing.T) {
	root := rdadtest.PrivateTempDir(t)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, extra        string
		private, protected bool
	}{
		{"owner-only", "", true, true},
		{"public-read", "(A;;FR;;;WD)", false, true},
		{"public-write", "(A;;FW;;;WD)", false, false},
		{"public-delete", "(A;;SD;;;WD)", false, false},
		{"public-change-acl", "(A;;WD;;;WD)", false, false},
		{"children-public-write", "(A;CIIO;FW;;;WD)", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(root, tc.name)
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")" + tc.extra)
			if err != nil {
				t.Fatal(err)
			}
			acl, _, err := sd.DACL()
			if err != nil {
				t.Fatal(err)
			}
			if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := protectedfs.Private(path, info); got != tc.private {
				t.Errorf("Private = %v, want %v", got, tc.private)
			}
			if got := protectedfs.WriteProtected(path, info); got != tc.protected {
				t.Errorf("WriteProtected = %v, want %v", got, tc.protected)
			}
		})
	}
}
