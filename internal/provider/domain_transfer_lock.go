package provider

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/opusdns/opusdns-go-client/models"
	"github.com/opusdns/opusdns-go-client/opusdns"
)

// After a registration, OpusDNS queues a job that sets clientTransferProhibited
// when the TLD supports a transfer lock. The create response does not show the
// lock yet, and the API takes no transfer_lock at create time. The provider
// therefore races that job:
//
//   - transfer_lock = true: the provider's own add can arrive after the job.
//     The registry then answers EPP 2306 "status is already associated", which
//     means the desired state is reached.
//   - transfer_lock = false: the job locks the domain after Create returned, and
//     the next refresh shows a diff. The provider waits for the lock and removes
//     it.
//
// These are workarounds until the API accepts transfer_lock on create.
var (
	// autoLockWait is how long Create waits for the automatic lock of a new
	// registration when transfer_lock is false.
	autoLockWait = 60 * time.Second
	// autoLockPollInterval is the pause between two reads while waiting.
	autoLockPollInterval = 2 * time.Second
)

// isTransferLockAlreadySet reports whether err is the registry's answer to
// adding clientTransferProhibited to a domain that already has it.
func isTransferLockAlreadySet(err error) bool {
	var apiErr *opusdns.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.StatusCode == http.StatusUnprocessableEntity &&
		strings.Contains(apiErr.Message, clientTransferProhibitedStatus) &&
		strings.Contains(apiErr.Message, "already associated")
}

// changeTransferLock adds or removes clientTransferProhibited.
func (r *DomainResource) changeTransferLock(ctx context.Context, domainID string, lock bool) (*models.Domain, error) {
	changes := &models.StatusChanges{}
	if lock {
		changes.Add = []models.DomainClientStatus{clientTransferProhibitedStatus}
	} else {
		changes.Remove = []models.DomainClientStatus{clientTransferProhibitedStatus}
	}
	return r.client.Domains.UpdateDomain(ctx, domainID, &models.DomainUpdateRequest{StatusChanges: changes})
}

// waitForAutoLock reads the domain until it shows the transfer lock or
// autoLockWait has passed. It returns the last read and whether it was locked.
func (r *DomainResource) waitForAutoLock(ctx context.Context, domainID string) (*models.Domain, bool, error) {
	deadline := time.Now().Add(autoLockWait)
	var current *models.Domain
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return current, false, ctx.Err()
		case <-time.After(autoLockPollInterval):
		}
		d, err := r.client.Domains.GetDomain(ctx, domainID)
		if err != nil {
			return current, false, err
		}
		current = d
		if domainHasClientTransferProhibited(d) {
			return d, true, nil
		}
	}
	return current, false, nil
}

// reconcileNewDomainTransferLock brings a domain that Create just registered
// or transferred to the desired lock state. lockConfirmed is true when the
// registry reported the lock as already set; the returned domain may not show
// it yet, so the caller must store transfer_lock = true itself.
func (r *DomainResource) reconcileNewDomainTransferLock(ctx context.Context, domain *models.Domain, want, registered bool) (result *models.Domain, lockConfirmed bool, diags diag.Diagnostics) {
	domainID := string(domain.DomainID)
	has := domainHasClientTransferProhibited(domain)

	if want {
		if has {
			return domain, false, nil
		}
		updated, err := r.changeTransferLock(ctx, domainID, true)
		if err == nil {
			return updated, false, nil
		}
		if !isTransferLockAlreadySet(err) {
			diags.AddError("Error setting transfer_lock on new domain", formatAPIError(err))
			return domain, false, diags
		}
		tflog.Debug(ctx, "transfer lock was already set by the automatic lock job", map[string]any{"domain_id": domainID})
		current, gErr := r.client.Domains.GetDomain(ctx, domainID)
		if gErr != nil {
			return domain, true, nil
		}
		return current, true, nil
	}

	if !has && registered {
		current, locked, err := r.waitForAutoLock(ctx, domainID)
		if err != nil {
			diags.AddError("Error reading new domain while waiting for its automatic transfer lock", formatAPIError(err))
			return domain, false, diags
		}
		if current != nil {
			domain = current
		}
		if !locked {
			return domain, false, nil
		}
		has = true
	}

	if has {
		updated, err := r.changeTransferLock(ctx, domainID, false)
		if err != nil {
			diags.AddError("Error removing transfer_lock on new domain", formatAPIError(err))
			return domain, false, diags
		}
		return updated, false, nil
	}
	return domain, false, nil
}
