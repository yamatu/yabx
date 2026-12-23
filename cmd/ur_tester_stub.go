//go:build !xray

package cmd

import "context"

func urKernelAvailable() (string, bool) {
	return "", false
}

func probeViaXrayKernel(_ context.Context, opts urTestTarget) urTestOutcome {
	return urTestOutcome{
		ID:       opts.LineID,
		Expected: opts.ExpectedIP,
		Name:     opts.Name,
		Err:      "this V2bX binary was built without the xray core tag",
	}
}
