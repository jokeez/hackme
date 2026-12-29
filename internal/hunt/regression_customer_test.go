package hunt

import "testing"

func TestValidateCustomerRepoRefFailClosed(t *testing.T) {
	if _, err := ValidateCustomerRepoRef(CustomerRepoRef{}); err == nil {
		t.Fatal("missing pin must fail")
	}
	if _, err := ValidateCustomerRepoRef(CustomerRepoRef{
		Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Path:   "../secret",
	}); err == nil {
		t.Fatal("path traversal must fail")
	}
	if _, err := ValidateCustomerRepoRef(CustomerRepoRef{
		Commit:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Path:    "/tmp/customer",
		HubOnly: true,
	}); err == nil {
		t.Fatal("hub path must fail")
	}
	if _, err := ValidateCustomerRepoRef(CustomerRepoRef{
		Commit:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		GitURL:  "http://example.invalid/repo.git",
		HubOnly: true,
	}); err == nil {
		t.Fatal("hub http git_url must fail")
	}
	if _, err := ValidateCommitSHA("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"); err != nil {
		t.Fatal(err)
	}
}
