package acme

import (
	"testing"

	"github.com/go-acme/lego/v4/certcrypto"
)

// TestCertKeyType: certificates from the CA get a P-384 key (task 218), never lego's EC256 default.
func TestCertKeyType(t *testing.T) {
	if CertKeyType != certcrypto.EC384 {
		t.Fatalf("CertKeyType = %v, want EC384", CertKeyType)
	}
}
