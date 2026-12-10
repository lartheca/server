package auth

import (
	"strings"
	"testing"
)

func TestHashSecret(t *testing.T) {
	for _, secret := range []string{"a long password", "123456"} {
		first, err := HashSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		second, err := HashSecret(secret)
		if err != nil || first == second {
			t.Fatal("hashes must use independent salts")
		}
		if !VerifySecret(secret, first) || !VerifySecret(secret, second) {
			t.Fatal("valid secret rejected")
		}
		if VerifySecret(secret+"x", first) {
			t.Fatal("wrong secret accepted")
		}
		for _, invalid := range []string{
			"",
			first + "$",
			strings.Replace(first, "v=19", "v=16", 1),
			strings.Replace(first, "m=65536", "m=999999999", 1),
			strings.Replace(first, "t=3", "t=0", 1),
			strings.Replace(first, "p=4", "p=0", 1),
			first[:len(first)-1] + "!",
		} {
			if VerifySecret(secret, invalid) {
				t.Fatal("malformed hash accepted")
			}
		}
	}
	for _, secret := range []string{"", strings.Repeat("x", 1025)} {
		if hash, err := HashSecret(secret); err == nil || hash != "" {
			t.Fatal("invalid secret accepted")
		}
	}
}
