package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// PackageLimits bound all packages of a workspace. A value that is not positive means no limit.
type PackageLimits struct {
	Stored int64
	// Downloaded is for one month.
	Downloaded int64
}

// PackageUsage is what the packages of a workspace take now, and what was downloaded of them in one month.
type PackageUsage struct {
	// Stored counts the stored packages and the places that running builds have reserved. A build that ended keeps no reservation.
	Stored int64
	// Served is what the control plane sent. It is measured.
	Served int64
	// Linked is the size of the packages that links to the bucket were made for. It is an estimate, because the bucket does not say whether a link was used once, often or never.
	Linked int64
}

// Downloaded is what counts towards the plan.
func (u PackageUsage) Downloaded() int64 { return u.Served + u.Linked }

// Full reports why the workspace cannot store any further package, or returns nil.
func (l PackageLimits) Full(u PackageUsage) error {
	if l.Stored > 0 && u.Stored >= l.Stored {
		return &QuotaError{Code: cloudapi.CodePackagesExhausted, Reason: fmt.Sprintf("The packages of this workspace take all of the %s that your plan can store. Packages are deleted when their retention ends, and a larger plan stores more.", SizeText(l.Stored))}
	}
	if l.Downloaded > 0 && u.Downloaded() >= l.Downloaded {
		return &QuotaError{Code: cloudapi.CodePackagesExhausted, Reason: fmt.Sprintf("Downloads of this workspace's packages have used the %s that your plan includes in a month. New packages can be stored again next month or with a larger plan. The ones you have can still be downloaded.", SizeText(l.Downloaded))}
	}
	return nil
}

// admit checks that a package fits beside u.
func (l PackageLimits) admit(a BuildArtifact, u PackageUsage) error {
	if err := l.Full(u); err != nil {
		return err
	}
	if l.Stored > 0 && u.Stored+a.Size > l.Stored {
		return &QuotaError{Code: cloudapi.CodePackagesExhausted, Reason: fmt.Sprintf("The packages of this workspace take %s of the %s that your plan can store, so there is no room for %s with %s. Packages are deleted when their retention ends, and a larger plan stores more.", SizeText(u.Stored), SizeText(l.Stored), a.Name, SizeText(a.Size))}
	}
	return nil
}

// SizeText writes a size in the units of the plans, rounded up.
func SizeText(bytes int64) string {
	const mib, gib, tib = 1 << 20, 1 << 30, 1 << 40
	if bytes <= gib-mib {
		return fmt.Sprintf("%d MiB", (bytes+mib-1)/mib)
	}
	unit, name := int64(gib), " GiB"
	if bytes >= tib {
		unit, name = tib, " TiB"
	}
	tenths := (bytes*10 + unit - 1) / unit
	return strings.TrimSuffix(strconv.FormatFloat(float64(tenths)/10, 'f', 1, 64), ".0") + name
}

// MachineTime is time of the launcher's machines in the current day and month, both in UTC.
type MachineTime struct {
	Day   time.Duration
	Month time.Duration
}

// MachineUse is the time that machines have existed. Reserved is Used with the longest time that the machines that still exist can have.
type MachineUse struct {
	Used     MachineTime
	Reserved MachineTime
}

// MachineGrace is how much longer than its build a machine can exist: it starts before the build is claimed, and the cloud deletes it at this time at the latest.
const MachineGrace = 30 * time.Minute

// Admits reports whether another build with this deadline fits into the budget b beside used, even if it takes as long as it can. Zero values of b mean no limit.
func (b MachineTime) Admits(used MachineTime, maxMinutes int64, now time.Time) bool {
	longest := time.Duration(maxMinutes)*time.Minute + MachineGrace
	day, month := dayStart(now).AddDate(0, 0, 1), MonthStart(now).AddDate(0, 1, 0)
	return (b.Day <= 0 || used.Day+min(longest, day.Sub(now)) <= b.Day) &&
		(b.Month <= 0 || used.Month+min(longest, month.Sub(now)) <= b.Month)
}

func dayStart(now time.Time) time.Time {
	year, month, day := now.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// UsageStore keeps what builds use beside credits.
type UsageStore interface {
	// PackageUsage returns the downloads of the month from periodStart.
	PackageUsage(ctx context.Context, workspaceID int64, periodStart time.Time) (PackageUsage, error)
	// AddPackageDownload adds to the Served and Linked bytes of the month from periodStart.
	AddPackageDownload(ctx context.Context, workspaceID int64, periodStart time.Time, served, linked int64) error
	MachineUse(ctx context.Context, now time.Time) (MachineUse, error)
	// SetBuildSent records what the runner says that the machine of a running build has sent.
	SetBuildSent(ctx context.Context, buildID, bytes int64) error
}
