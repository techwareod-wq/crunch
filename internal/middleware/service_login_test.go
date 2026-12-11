package middleware

import (
	"strings"
	"testing"
)

func TestSetAdminServiceLogin(t *testing.T) {
	t.Cleanup(func() { _ = SetAdminServiceLogin("", "") })
	long := strings.Repeat("x", minAdminServiceTokenLen)

	if err := SetAdminServiceLogin("", ""); err != nil || isAdminServiceToken("") {
		t.Fatalf("both empty must be off without error: err=%v", err)
	}
	if err := SetAdminServiceLogin(long, ""); err == nil {
		t.Fatal("token without email must fail")
	}
	if err := SetAdminServiceLogin("", "a@b.c"); err == nil {
		t.Fatal("email without token must fail")
	}
	if err := SetAdminServiceLogin("short", "a@b.c"); err == nil {
		t.Fatal("short token must fail")
	}
	if err := SetAdminServiceLogin(long, " A@B.C "); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	if !isAdminServiceToken(long) || isAdminServiceToken(long+"y") || isAdminServiceToken("") {
		t.Fatal("token match must be exact")
	}
	if adminServiceEmail != "a@b.c" {
		t.Fatalf("email not normalised: %q", adminServiceEmail)
	}
}
