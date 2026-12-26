package auth

import "testing"

func TestWave4GetTOTPSessionManagerSingleton(t *testing.T) {
	a := GetTOTPSessionManager()
	if a == nil {
		t.Fatal("nil TOTP session manager")
	}
	if b := GetTOTPSessionManager(); b != a {
		t.Error("GetTOTPSessionManager should return singleton")
	}
}
