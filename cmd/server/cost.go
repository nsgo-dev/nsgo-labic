package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// unitPrices are what the operator pays, in US dollars.
type unitPrices struct {
	machineHour float64
	// storedGiB is for a month of 30 days.
	storedGiB float64
	sentGiB   float64
	servedGiB float64
	linkedGiB float64
}

// costs is what one plan, target or workspace used.
type costs struct {
	name      string
	builds    int64
	machine   time.Duration
	gibDays   float64
	sentGiB   float64
	servedGiB float64
	linkedGiB float64
}

func (c costs) usd(p unitPrices) float64 {
	return c.machine.Hours()*p.machineHour + c.gibDays/30*p.storedGiB + c.sentGiB*p.sentGiB + c.servedGiB*p.servedGiB + c.linkedGiB*p.linkedGiB
}

func runCost(args []string) error {
	machineHour, err := config.MachineHourUSD(os.Getenv)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	flags := flag.NewFlagSet("cost", flag.ExitOnError)
	month := flags.String("month", now.Format("2006-01"), "the month in UTC, as YYYY-MM")
	prices := unitPrices{}
	flags.Float64Var(&prices.machineHour, "machine-hour", machineHour, "US dollars for an hour of a build machine")
	flags.Float64Var(&prices.storedGiB, "stored-gib", 0.02, "US dollars for a GiB of packages in a month")
	flags.Float64Var(&prices.sentGiB, "sent-gib", 0.12, "US dollars for a GiB that build machines send")
	flags.Float64Var(&prices.servedGiB, "served-gib", 0.12, "US dollars for a GiB of packages that the control plane sends")
	flags.Float64Var(&prices.linkedGiB, "linked-gib", 0.12, "US dollars for a GiB of packages that the bucket sends")
	flags.Parse(args)
	start, err := time.Parse("2006-01", *month)
	if err != nil {
		return fmt.Errorf("--month must be a month such as %s", now.Format("2006-01"))
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	builds, downloads, err := db.CostsOfMonth(ctx, start, now)
	if err != nil {
		return err
	}
	writeCosts(os.Stdout, *month, prices, builds, downloads)
	return nil
}

// writeCosts prints the costs of a month by plan, target and workspace. The store does not know the target of a download, so the targets have none.
func writeCosts(w io.Writer, month string, prices unitPrices, builds []store.BuildCost, downloads []store.DownloadCost) {
	const gib = 1 << 30
	byPlan, byTarget, byWorkspace := []*costs{}, []*costs{}, []*costs{}
	find := func(list *[]*costs, name string) *costs {
		if at := slices.IndexFunc(*list, func(c *costs) bool { return c.name == name }); at >= 0 {
			return (*list)[at]
		}
		found := &costs{name: name}
		*list = append(*list, found)
		return found
	}
	planName := func(id string) string {
		if id == "" {
			return plans.All[0].ID
		}
		return id
	}
	workspaceName := func(id int64, name string) string { return fmt.Sprintf("%d %s", id, name) }
	for _, b := range builds {
		for _, c := range []*costs{find(&byPlan, planName(b.Plan)), find(&byTarget, b.Target), find(&byWorkspace, workspaceName(b.WorkspaceID, b.Workspace))} {
			c.builds += b.Builds
			c.machine += b.Machine
			c.gibDays += b.StoredGiBDays
			c.sentGiB += float64(b.Sent) / gib
		}
	}
	for _, d := range downloads {
		for _, c := range []*costs{find(&byPlan, planName(d.Plan)), find(&byWorkspace, workspaceName(d.WorkspaceID, d.Workspace))} {
			c.servedGiB += float64(d.Served) / gib
			c.linkedGiB += float64(d.Linked) / gib
		}
	}
	total := costs{name: "total"}
	for _, c := range byPlan {
		total.builds += c.builds
		total.machine += c.machine
		total.gibDays += c.gibDays
		total.sentGiB += c.sentGiB
		total.servedGiB += c.servedGiB
		total.linkedGiB += c.linkedGiB
	}
	fmt.Fprintf(w, "Costs of %s in US dollars. Machine time, builds and served downloads are measured. Stored, sent and linked are estimates.\n", month)
	for _, table := range []struct {
		title string
		rows  []*costs
	}{{"plan", byPlan}, {"target", byTarget}, {"workspace", byWorkspace}, {"", []*costs{&total}}} {
		slices.SortStableFunc(table.rows, func(a, b *costs) int {
			switch x, y := a.usd(prices), b.usd(prices); {
			case x > y:
				return -1
			case x < y:
				return 1
			}
			return 0
		})
		fmt.Fprintf(w, "\n%s\tbuilds\tmachine_hours\tstored_gib_days\tsent_gib\tserved_gib\tlinked_gib\tusd\n", table.title)
		for _, c := range table.rows {
			fmt.Fprintf(w, "%s\t%d\t%.2f\t%.2f\t%.2f\t%.2f\t%.2f\t%.2f\n", c.name, c.builds, c.machine.Hours(), c.gibDays, c.sentGiB, c.servedGiB, c.linkedGiB, c.usd(prices))
		}
	}
}
