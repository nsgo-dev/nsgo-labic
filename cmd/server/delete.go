package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// deletion is what an operator asks to delete: a team by its id, or an account by its login.
type deletion struct {
	workspaceID int64
	login       string
	// confirm repeats the name of the team or the login. Without it, nothing is deleted.
	confirm string
}

// runDelete deletes a workspace or an account for a customer who cannot do it on the pages.
func runDelete(args []string) error {
	flags := flag.NewFlagSet("delete", flag.ExitOnError)
	d := deletion{}
	flags.Int64Var(&d.workspaceID, "workspace", 0, "id of a team workspace to delete")
	flags.StringVar(&d.login, "login", "", "GitHub login of an account to delete with its personal workspace")
	flags.StringVar(&d.confirm, "confirm", "", "the name of the workspace, or the login again; without it, the command only shows what it would delete")
	flags.Parse(args)
	if flags.NArg() > 0 || (d.login == "") == (d.workspaceID == 0) {
		return errors.New("use delete --workspace <id> or delete --login <login>, and add --confirm <name or login> to delete")
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if !cfg.Builds.Enabled {
		return errors.New("builds are off, so no control plane would finish the deletion")
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	return d.run(ctx, os.Stdout, db, cfg.SecretKey, time.Now())
}

func (d deletion) run(ctx context.Context, out io.Writer, st store.Store, secretKey []byte, now time.Time) error {
	if d.login != "" {
		return d.account(ctx, out, st, secretKey, now)
	}
	workspace, err := st.WorkspaceByID(ctx, d.workspaceID)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("workspace %d does not exist, or it is deleted already", d.workspaceID)
	}
	if err != nil {
		return err
	}
	if workspace.Personal() {
		members, err := st.WorkspaceMembers(ctx, workspace.ID)
		if err != nil || len(members) != 1 {
			return errors.Join(errors.New("a personal workspace goes with its account: use --login"), err)
		}
		return fmt.Errorf("a personal workspace goes with its account: use --login %s", members[0].Login)
	}
	if err := describe(ctx, out, st, workspace, now); err != nil {
		return err
	}
	if d.confirm == "" {
		fmt.Fprintf(out, "Nothing was deleted. Add --confirm %q to delete it.\n", workspace.Name)
		return nil
	}
	if d.confirm != workspace.Name {
		return errors.New("--confirm is not the name of the workspace")
	}
	if err := st.DeleteWorkspace(ctx, workspace.ID, 0, now); err != nil {
		return err
	}
	fmt.Fprintln(out, "The workspace is deleted. "+restLater)
	return nil
}

const restLater = "The running control plane stops its builds within a minute, and deletes packages, logs and builds about an hour later."

func (d deletion) account(ctx context.Context, out io.Writer, st store.Store, secretKey []byte, now time.Time) error {
	user, err := st.UserByLogin(ctx, d.login)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no account has the login %s", d.login)
	}
	if err != nil {
		return err
	}
	personal, err := st.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		return err
	}
	if err := describe(ctx, out, st, personal, now); err != nil {
		return err
	}
	inUse, err := server.AccountInUse(ctx, st, user.ID, now)
	if err != nil {
		return err
	}
	if inUse {
		return errors.New("the account has agents, cloud accounts or jobs: revoke them first")
	}
	if d.confirm == "" {
		fmt.Fprintf(out, "Nothing was deleted. Add --confirm %s to delete the account.\n", user.Login)
		return nil
	}
	if !strings.EqualFold(d.confirm, user.Login) {
		return errors.New("--confirm is not the login of the account")
	}
	period := store.MonthStart(now)
	_, err = st.DeleteAccount(ctx, store.AccountDeletion{
		UserID: user.ID, PeriodStart: period, Hold: store.FreeBuildHold{Key: server.FreeBuildKey(secretKey, user.GitHubID), EndsAt: period.AddDate(0, 1, 0)},
	}, now)
	var needed *store.SoleOwnerError
	if errors.As(err, &needed) {
		for _, workspace := range needed.Workspaces {
			fmt.Fprintf(out, "only owner of workspace %d %q\n", workspace.ID, workspace.Name)
		}
		return errors.New("the account is the only owner of a team: delete the team first, or let the customer make someone else an owner")
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "The account is deleted. "+restLater)
	return nil
}

// describe prints a workspace and refuses one that somebody still pays for.
func describe(ctx context.Context, out io.Writer, st store.Store, workspace store.Workspace, now time.Time) error {
	members, err := st.WorkspaceMembers(ctx, workspace.ID)
	if err != nil {
		return err
	}
	usage, err := st.BuildUsage(ctx, workspace.ID, store.MonthStart(now))
	if err != nil {
		return err
	}
	plan := plans.ForWorkspace(workspace)
	fmt.Fprintf(out, "workspace %d %q (%s): %d members, %d builds this month, %d prepaid credits\n", workspace.ID, workspace.Name, plan.Name, len(members), usage.Builds, usage.Balance)
	if workspace.PlanFromStripe && plan.Paid() {
		return errors.New("the workspace has a subscription: cancel it in Stripe, and try again when its plan has ended")
	}
	return nil
}
