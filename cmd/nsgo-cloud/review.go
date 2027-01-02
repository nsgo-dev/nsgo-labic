package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func reviewCommand(ctx context.Context, args []string) error {
	if len(args) < 2 || strings.Trim(args[1], "0123456789") != "" || args[1] == "" || args[1][0] == '0' {
		return errors.New("provide a build ID")
	}
	var notes string
	if args[0] == "resubmit" {
		if (len(args) != 5 && len(args) != 7) || args[2] != "--notes" || args[len(args)-1] != "--confirm" || len(args) == 7 && args[4] != "--video" {
			return errors.New("use nsgo-cloud resubmit <build-id> --notes <file> [--video <file>] --confirm")
		}
		info, err := os.Lstat(args[3])
		if err != nil || !info.Mode().IsRegular() || info.Size() > 16000 {
			return errors.New("choose a UTF-8 review notes file")
		}
		raw, err := os.ReadFile(args[3])
		notes = strings.TrimSpace(string(raw))
		if err != nil || !utf8.ValidString(notes) || notes == "" || utf8.RuneCountInString(notes) > 4000 {
			return errors.New("use 1 to 4000 characters for review notes")
		}
	} else if len(args) != 2 {
		return errors.New("use nsgo-cloud review <build-id>")
	}
	c, _, err := session(ctx)
	if err != nil {
		return err
	}
	b, err := c.Build(ctx, args[1])
	if err != nil {
		return err
	}
	if b.Publication == "" {
		return errors.New("build has no store transfer")
	}
	if notes == "" {
		fmt.Printf("Build %s  %s  %s  transfer=%s", b.ID, b.Target, b.Ref, b.Publication)
		if b.ReviewCheckedAt != nil && b.Review != "" {
			fmt.Printf("  review=%s  checked=%s", b.Review, b.ReviewCheckedAt.UTC().Format(time.RFC3339))
		} else {
			fmt.Print("  review=unconfirmed")
		}
		fmt.Println()
		return nil
	}
	if b.Target != "ios" || b.Review != "rejected" || b.CommitSHA == "" {
		return errors.New("only an iOS rejection with the same binary can be resubmitted")
	}
	in := cloudapi.ProjectRequest{Target: b.Target, Commit: b.CommitSHA, Correction: &cloudapi.ReviewCorrection{Build: b.ID, Notes: notes, Confirm: true}}
	if len(args) == 7 {
		if err := attachVideo(ctx, c, b.Workspace, in, args[5]); err != nil {
			return err
		}
	}
	out, err := c.ConnectProject(ctx, b.Workspace, in)
	if err != nil {
		return err
	}
	if out.ReviewState != "waiting_for_review" && out.ReviewState != "in_review" {
		return errors.New("submission not confirmed, check the review status")
	}
	fmt.Printf("Build %s  %s  %s\n", b.ID, out.Identifier, out.ReviewState)
	return nil
}
