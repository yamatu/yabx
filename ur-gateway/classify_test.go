package main

import "testing"

func TestClassifyAndSelectHonestResidential(t *testing.T) {
	results := []ProbeResult{
		{
			ProviderID: "prov-res",
			Country:    "US",
			OK:         true,
			IP:         "73.1.2.3",
			MS:         220,
			IPPure: map[string]any{
				"ip":             "73.1.2.3",
				"countryCode":    "US",
				"city":           "Los Angeles",
				"asOrganization": "Comcast Cable Communications",
				"isResidential":  true,
				"fraudScore":     float64(4),
			},
		},
		{
			// Claimed residential by IPPure, but ip-api flags hosting=true -> must be downgraded to dc!
			ProviderID: "prov-fake-res",
			Country:    "US",
			OK:         true,
			IP:         "45.1.2.3",
			MS:         120,
			IPPure: map[string]any{
				"ip":             "45.1.2.3",
				"countryCode":    "US",
				"city":           "New York",
				"asOrganization": "DigitalOcean",
				"isResidential":  true,
				"fraudScore":     float64(5),
			},
		},
		{
			// Not residential, not hosting, low fraud -> isp.
			ProviderID: "prov-isp",
			Country:    "JP",
			OK:         true,
			IP:         "126.1.2.3",
			MS:         180,
			IPPure: map[string]any{
				"ip":             "126.1.2.3",
				"countryCode":    "JP",
				"city":           "Tokyo",
				"asOrganization": "SoftBank BB Corp",
				"isResidential":  false,
				"fraudScore":     float64(10),
			},
		},
	}

	ipapi := map[string]ipAPIItem{
		"73.1.2.3":  {Status: "success", CountryCode: "US", City: "Los Angeles", ISP: "Comcast Cable", Hosting: false, Proxy: false, Query: "73.1.2.3"},
		"45.1.2.3":  {Status: "success", CountryCode: "US", City: "New York", ISP: "DigitalOcean LLC", Hosting: true, Proxy: false, Query: "45.1.2.3"},
		"126.1.2.3": {Status: "success", CountryCode: "JP", City: "Tokyo", ISP: "SoftBank", Hosting: false, Proxy: false, Query: "126.1.2.3"},
	}

	lines := classifyAndSelect(results, ipapi, 4, 3)
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3", len(lines))
	}
	byPID := map[string]Line{}
	for _, l := range lines {
		byPID[l.ProviderID] = l
	}
	if byPID["prov-res"].Kind != kindResidential {
		t.Errorf("prov-res kind = %q, want res", byPID["prov-res"].Kind)
	}
	if byPID["prov-fake-res"].Kind != kindDatacenter {
		t.Errorf("prov-fake-res kind = %q, want dc (hosting flag must downgrade)", byPID["prov-fake-res"].Kind)
	}
	if byPID["prov-isp"].Kind != kindISP {
		t.Errorf("prov-isp kind = %q, want isp", byPID["prov-isp"].Kind)
	}
}
