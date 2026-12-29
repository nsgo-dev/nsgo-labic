package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// runAllow lets a GitHub account sign in to a closed deployment, keeps one out, or lists the decisions.
func runAllow(args []string) error {
	flags := flag.NewFlagSet("allow", flag.ExitOnError)
	login := flags.String("login", "", "GitHub login; without it, the command lists who was allowed or revoked")
	note := flags.String("note", "", "why, for other operators")
	revoke := flags.Bool("revoke", false, "keep the account out and end its sessions")
	flags.Parse(args)
	if flags.NArg() > 0 || (*login == "" && (*revoke || *note != "")) || (*revoke && *note != "") {
		return errors.New("use allow, allow --login X [--note text] or allow --login X --revoke")
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if *login == "" {
		return listAccess(ctx, os.Stdout, db)
	}
	// Anyone may ask GitHub which account has a login, so this needs no key.
	account, err := newGitHub(cfg.GitHub, nil).LookupUser(ctx, "", *login)
	if errors.Is(err, githubclient.ErrUserNotFound) {
		return fmt.Errorf("no GitHub account has the login %s", *login)
	}
	if err != nil {
		return err
	}
	return changeAccess(ctx, os.Stdout, db, cfg, account, *note, *revoke, time.Now())
}

func changeAccess(ctx context.Context, out io.Writer, st store.AccessStore, cfg config.Config, account githubclient.User, note string, revoke bool, now time.Time) error {
	if revoke {
		if err := st.RevokeAccess(ctx, account.ID, account.Login, now); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s (%d) is signed out and cannot sign in again. Builds of its workspaces go on until you suspend them.\n", account.Login, account.ID)
		return nil
	}
	if err := st.GrantAccess(ctx, store.AccessGrant{GitHubID: account.ID, Login: account.Login, Note: note, CreatedAt: now}); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s (%d) can sign in\n", account.Login, account.ID)
	if cfg.Edition != config.Official {
		fmt.Fprintf(out, "LABIC_EDITION is %s, which lets every GitHub account sign in. Set it to official to admit only some.\n", cfg.Edition)
	}
	return nil
}

func listAccess(ctx context.Context, out io.Writer, st store.AccessStore) error {
	grants, err := st.AccessGrants(ctx)
	if err != nil {
		return err
	}
	for _, grant := range grants {
		state, since := "allowed", grant.CreatedAt
		if grant.RevokedAt != nil {
			state, since = "revoked", *grant.RevokedAt
		}
		fmt.Fprintf(out, "%s\t%d\t%s %s\t%s\n", grant.Login, grant.GitHubID, state, since.UTC().Format(time.DateOnly), grant.Note)
	}
	return nil
}
