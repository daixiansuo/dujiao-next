package userauthhttp

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	userdomain "github.com/dujiao-next/internal/modules/identity/user/domain"

	"github.com/gin-gonic/gin"
)

type sourceTestTOTPService struct{}

func (sourceTestTOTPService) GetStatus(uint) (*UserTOTPStatus, error) {
	return &UserTOTPStatus{}, nil
}
func (sourceTestTOTPService) Setup(uint) (*UserTOTPSetupResult, error) {
	return &UserTOTPSetupResult{}, nil
}
func (sourceTestTOTPService) Enable(uint, string) (*UserTOTPEnableResult, error) {
	return &UserTOTPEnableResult{}, nil
}
func (sourceTestTOTPService) Disable(uint, string, bool) error { return nil }
func (sourceTestTOTPService) RegenerateRecoveryCodes(uint, string) ([]string, error) {
	return nil, nil
}
func (sourceTestTOTPService) VerifyChallengeCode(uint, string) error         { return nil }
func (sourceTestTOTPService) VerifyChallengeRecoveryCode(uint, string) error { return nil }

type sourceTest2FAAuth struct {
	source string
}

func (s sourceTest2FAAuth) ParseUserChallengeToken(string) (*UserChallengeClaims, error) {
	return &UserChallengeClaims{
		UserID:      42,
		JTI:         "source-test-jti",
		LoginSource: s.source,
	}, nil
}

func (sourceTest2FAAuth) CompleteLoginAfter2FA(context.Context, uint, bool) (*AuthLoginResult, error) {
	now := time.Now()
	return &AuthLoginResult{
		User: &userdomain.User{
			ID:    42,
			Email: "buyer@example.com",
		},
		Token:     "access-token",
		ExpiresAt: now.Add(time.Hour),
	}, nil
}

func (sourceTest2FAAuth) GetUserEmail(uint) (string, error) {
	return "buyer@example.com", nil
}

type sourceTestChallengeStore struct{}

func (sourceTestChallengeStore) IsRevoked(context.Context, string) bool { return false }
func (sourceTestChallengeStore) BumpFails(context.Context, string) int64 {
	return 0
}
func (sourceTestChallengeStore) Revoke(context.Context, string) {}

type sourceTestLoginRecord struct {
	source string
	status string
}

type sourceTestLoginRecorder struct {
	records []sourceTestLoginRecord
}

func (r *sourceTestLoginRecorder) Record(_ string, _ uint, status, _, source, _, _, _ string) {
	r.records = append(r.records, sourceTestLoginRecord{source: source, status: status})
}

func TestVerifyUser2FAPreservesLoginSource(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, source := range []string{constants.LoginLogSourceWeb, constants.LoginLogSourceGoogle, constants.LoginLogSourceTelegram} {
		t.Run(source, func(t *testing.T) {
			loginRecorder := &sourceTestLoginRecorder{}
			handler := NewUser2FAHandler(
				sourceTestTOTPService{},
				sourceTest2FAAuth{source: source},
				sourceTestChallengeStore{},
				loginRecorder,
			)
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			context.Request = httptest.NewRequest(
				http.MethodPost,
				"/api/v1/auth/login/verify-2fa",
				bytes.NewBufferString(`{"challenge_token":"challenge","code":"123456"}`),
			)
			context.Request.Header.Set("Content-Type", "application/json")

			handler.VerifyUser2FA(context)

			if len(loginRecorder.records) != 1 {
				t.Fatalf("login records = %d, want 1", len(loginRecorder.records))
			}
			if loginRecorder.records[0].source != source {
				t.Fatalf("login source = %q, want %q", loginRecorder.records[0].source, source)
			}
			if loginRecorder.records[0].status != constants.LoginLogStatusSuccess {
				t.Fatalf("login status = %q", loginRecorder.records[0].status)
			}
		})
	}
}

type pendingLoginService struct {
	UserLoginAuth
	UserTelegramOIDCService
	result *AuthLoginResult
}

func (s pendingLoginService) LoginStep1(context.Context, string, string, bool) (*AuthLoginResult, error) {
	return s.result, nil
}

func (s pendingLoginService) LoginWithTelegramOIDC(context.Context, string, string) (*AuthLoginResult, error) {
	return s.result, nil
}

func (s pendingLoginService) CompleteInviteRegistration(context.Context, string, string) (*AuthLoginResult, error) {
	return s.result, nil
}

func TestUser2FAChallengeOnlyRecordsPending(t *testing.T) {
	gin.SetMode(gin.TestMode)
	service := pendingLoginService{result: &AuthLoginResult{
		User:           &userdomain.User{ID: 42, Email: "buyer@example.com"},
		RequiresTOTP:   true,
		ChallengeToken: "challenge",
	}}
	for _, tt := range []struct {
		name, source, body string
		login              func(*gin.Context, LoginRecorder)
	}{
		{"web", constants.LoginLogSourceWeb, `{"email":"buyer@example.com","password":"test"}`, func(c *gin.Context, r LoginRecorder) {
			(&UserLoginHandler{auth: service, recorder: r}).UserLogin(c)
		}},
		{"google", constants.LoginLogSourceGoogle, "", func(c *gin.Context, r LoginRecorder) {
			(&UserGoogleHandler{recorder: r}).respondGoogleLoginResult(c, service.result)
		}},
		{"telegram", constants.LoginLogSourceTelegram, "", func(c *gin.Context, r LoginRecorder) {
			respondTelegramLoginSuccess(c, &UserTelegramHandler{recorder: r}, service.result)
		}},
		{"telegram_oidc", constants.LoginLogSourceTelegram, `{"code":"test","state":"test"}`, func(c *gin.Context, r LoginRecorder) {
			NewUserTelegramOIDCHandler(service, r).TelegramOIDCLoginCallback(c)
		}},
		{"invite", constants.LoginLogSourceWeb, `{"invite_ticket":"test","invite_code":"test"}`, func(c *gin.Context, r LoginRecorder) {
			NewUserInviteHandler(service, r).CompleteInviteRegistration(c)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := &sourceTestLoginRecorder{}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(tt.body))
			tt.login(c, logs)
			want := sourceTestLoginRecord{source: tt.source, status: constants.LoginLogStatusPending}
			if len(logs.records) != 1 || logs.records[0] != want {
				t.Fatalf("login records = %+v, want only %+v", logs.records, want)
			}
		})
	}
}
