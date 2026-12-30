package usecase_test

import (
	"context"
	"testing"

	"github.com/leksuu/platform/internal/modules/auth/domain"
	"github.com/leksuu/platform/internal/modules/auth/usecase"
)

// Registering or logging in with a would-be admin email grants nothing.
func TestRegisterAndLoginNeverGrantAdmin(t *testing.T) {
	ctx := context.Background()
	s := newService()
	u, err := s.Register(ctx, usecase.RegisterInput{Email: "admin@leksuu.app", Password: "password123"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Login(ctx, "admin@leksuu.app", "password123", "d1"); err != nil {
		t.Fatal(err)
	}
	_, roles, err := s.AccountState(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range roles {
		if r == domain.RoleAdmin {
			t.Fatalf("self-registered account got admin role: %v", roles)
		}
	}
}

func TestPasswordPolicy(t *testing.T) {
	ctx := context.Background()
	s := newService()
	if _, err := s.Register(ctx, usecase.RegisterInput{Email: "a@x.com", Password: "short"}); err != domain.ErrPasswordTooShort {
		t.Fatalf("register short password: want ErrPasswordTooShort, got %v", err)
	}
	u, err := s.Register(ctx, usecase.RegisterInput{Email: "a@x.com", Password: "password123"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, u.ID, "password123", "tiny"); err != domain.ErrPasswordTooShort {
		t.Fatalf("change short password: want ErrPasswordTooShort, got %v", err)
	}
	if err := s.AdminSetPassword(ctx, u.ID, "tiny"); err != domain.ErrPasswordTooShort {
		t.Fatalf("admin reset short password: want ErrPasswordTooShort, got %v", err)
	}
}

// Password change and admin reset revoke every refresh token.
func TestPasswordChangeRevokesSessions(t *testing.T) {
	ctx := context.Background()
	s := newService()
	u, _ := s.Register(ctx, usecase.RegisterInput{Email: "a@x.com", Password: "password123"})
	pair, err := s.Login(ctx, "a@x.com", "password123", "d1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, u.ID, "password123", "newpassword456"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refresh(ctx, pair.RefreshToken, "d1"); err == nil {
		t.Fatal("refresh token survived password change")
	}
	pair2, err := s.Login(ctx, "a@x.com", "newpassword456", "d1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AdminSetPassword(ctx, u.ID, "resetpassword789"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refresh(ctx, pair2.RefreshToken, "d1"); err == nil {
		t.Fatal("refresh token survived admin password reset")
	}
	// Logout-all revokes too.
	pair3, err := s.Login(ctx, "a@x.com", "resetpassword789", "d1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LogoutAll(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refresh(ctx, pair3.RefreshToken, "d1"); err == nil {
		t.Fatal("refresh token survived logout-all")
	}
}

func TestBootstrapFirstAdminGuards(t *testing.T) {
	ctx := context.Background()
	s := newService()
	// Pre-registered email is never promoted.
	if _, err := s.Register(ctx, usecase.RegisterInput{Email: "boss@x.com", Password: "password123"}); err != nil {
		t.Fatal(err)
	}
	if created, err := s.BootstrapFirstAdmin(ctx, "boss@x.com", "longbootstrap123"); err == nil || created {
		t.Fatalf("bootstrap promoted existing account: created=%v err=%v", created, err)
	}
	// Short bootstrap password refused.
	if _, err := s.BootstrapFirstAdmin(ctx, "root@x.com", "short"); err != domain.ErrPasswordTooShort {
		t.Fatalf("want ErrPasswordTooShort, got %v", err)
	}
	// Fresh email creates the first admin and can log in.
	created, err := s.BootstrapFirstAdmin(ctx, "root@x.com", "longbootstrap123")
	if err != nil || !created {
		t.Fatalf("bootstrap failed: created=%v err=%v", created, err)
	}
	if _, err := s.Login(ctx, "root@x.com", "longbootstrap123", "d1"); err != nil {
		t.Fatal(err)
	}
	// Second bootstrap is a no-op now that an admin exists.
	created, err = s.BootstrapFirstAdmin(ctx, "other@x.com", "longbootstrap123")
	if err != nil || created {
		t.Fatalf("second bootstrap should be no-op: created=%v err=%v", created, err)
	}
	if _, err := s.Login(ctx, "other@x.com", "longbootstrap123", "d1"); err == nil {
		t.Fatal("second bootstrap account should not exist")
	}
}
