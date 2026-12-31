package panel

import (
	"errors"
	"testing"
)

func TestGetSponsorsDisabled(t *testing.T) {
	svc := &PanelService{}
	got, err := svc.GetSponsors()
	if err != nil {
		t.Fatalf("GetSponsors() error = %v", err)
	}
	if got == nil || len(got.Sponsors) != 0 || got.Contact != "" {
		t.Fatalf("GetSponsors() = %+v, want empty SponsorList", got)
	}
}

func TestGetSponsorLogoDisabled(t *testing.T) {
	svc := &PanelService{}
	if _, _, err := svc.GetSponsorLogo("acme.png"); !errors.Is(err, ErrSponsorLogoUnknown) {
		t.Fatalf("GetSponsorLogo() error = %v, want ErrSponsorLogoUnknown", err)
	}
}
