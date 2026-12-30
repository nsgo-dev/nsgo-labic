package store

import (
	"context"
	"fmt"
	"time"
)

func (p *Postgres) Export(ctx context.Context) (Dump, error) {
	dump := Dump{Version: 1, ExportedAt: time.Now().UTC()}

	userRows, err := p.pool.Query(ctx, `
		select github_id, login, name, avatar_url, created_at from users where deleted_at is null order by id`)
	if err != nil {
		return Dump{}, err
	}
	for userRows.Next() {
		var u DumpUser
		if err := userRows.Scan(&u.GitHubID, &u.Login, &u.Name, &u.AvatarURL, &u.CreatedAt); err != nil {
			userRows.Close()
			return Dump{}, err
		}
		dump.Users = append(dump.Users, u)
	}
	userRows.Close()

	installationRows, err := p.pool.Query(ctx, `
		select u.github_id, i.github_id, i.account_login, i.created_at
		from installations i join users u on u.id = i.user_id order by i.id`)
	if err != nil {
		return Dump{}, err
	}
	for installationRows.Next() {
		var i DumpInstallation
		if err := installationRows.Scan(&i.UserGitHubID, &i.GitHubID, &i.AccountLogin, &i.CreatedAt); err != nil {
			installationRows.Close()
			return Dump{}, err
		}
		dump.Installations = append(dump.Installations, i)
	}
	installationRows.Close()

	repositoryRows, err := p.pool.Query(ctx, `
		select i.github_id, r.github_id, r.full_name, r.private
		from repositories r join installations i on i.id = r.installation_id order by r.id`)
	if err != nil {
		return Dump{}, err
	}
	for repositoryRows.Next() {
		var r DumpRepository
		if err := repositoryRows.Scan(&r.InstallationGitHubID, &r.GitHubID, &r.FullName, &r.Private); err != nil {
			repositoryRows.Close()
			return Dump{}, err
		}
		dump.Repositories = append(dump.Repositories, r)
	}
	repositoryRows.Close()

	agentRows, err := p.pool.Query(ctx, `
		select u.github_id, a.name, a.labels, a.source, a.os, a.arch, a.max_jobs, a.created_at
		from agents a join users u on u.id = a.user_id order by a.id`)
	if err != nil {
		return Dump{}, err
	}
	for agentRows.Next() {
		var a DumpAgent
		if err := agentRows.Scan(&a.UserGitHubID, &a.Name, &a.Labels, &a.Source, &a.OS, &a.Arch, &a.MaxJobs, &a.CreatedAt); err != nil {
			agentRows.Close()
			return Dump{}, err
		}
		dump.Agents = append(dump.Agents, a)
	}
	agentRows.Close()

	groupRows, err := p.pool.Query(ctx, `
		select u.github_id, g.name, g.created_at
		from agent_groups g join users u on u.id = g.user_id order by g.id`)
	if err != nil {
		return Dump{}, err
	}
	for groupRows.Next() {
		var g DumpGroup
		if err := groupRows.Scan(&g.UserGitHubID, &g.Name, &g.CreatedAt); err != nil {
			groupRows.Close()
			return Dump{}, err
		}
		dump.Groups = append(dump.Groups, g)
	}
	groupRows.Close()

	cloudRows, err := p.pool.Query(ctx, `
		select u.github_id, c.provider, c.name, c.project, c.zone, c.machine_type, c.image, c.created_at
		from cloud_accounts c join users u on u.id = c.user_id order by c.id`)
	if err != nil {
		return Dump{}, err
	}
	for cloudRows.Next() {
		var c DumpCloudAccount
		if err := cloudRows.Scan(&c.UserGitHubID, &c.Provider, &c.Name, &c.Project, &c.Zone,
			&c.MachineType, &c.Image, &c.CreatedAt); err != nil {
			cloudRows.Close()
			return Dump{}, err
		}
		dump.CloudAccounts = append(dump.CloudAccounts, c)
	}
	cloudRows.Close()

	auditRows, err := p.pool.Query(ctx, `
		select u.github_id, a.action, a.subject, a.created_at
		from audit_events a join users u on u.id = a.user_id order by a.id`)
	if err != nil {
		return Dump{}, err
	}
	for auditRows.Next() {
		var a DumpAudit
		if err := auditRows.Scan(&a.UserGitHubID, &a.Action, &a.Subject, &a.CreatedAt); err != nil {
			auditRows.Close()
			return Dump{}, err
		}
		dump.Audit = append(dump.Audit, a)
	}
	auditRows.Close()

	return dump, nil
}

// Import upserts business data by GitHub id. Sessions, tokens and job history
// are not imported: people sign in again and agents re-enroll on their hosts.
func (p *Postgres) Import(ctx context.Context, dump Dump) error {
	if dump.Version != 1 {
		return fmt.Errorf("store: unsupported dump version %d", dump.Version)
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	for _, u := range dump.Users {
		if _, err := tx.Exec(ctx, `
			insert into users (github_id, login, name, avatar_url, created_at)
			values ($1, $2, $3, $4, $5)
			on conflict (github_id) do update
			set login = excluded.login, name = excluded.name, avatar_url = excluded.avatar_url`,
			u.GitHubID, u.Login, u.Name, u.AvatarURL, u.CreatedAt); err != nil {
			return err
		}
	}
	for _, i := range dump.Installations {
		if _, err := tx.Exec(ctx, `
			insert into installations (user_id, github_id, account_login, created_at)
			select id, $2, $3, $4 from users where github_id = $1
			on conflict (github_id) do update
			set user_id = excluded.user_id, account_login = excluded.account_login`,
			i.UserGitHubID, i.GitHubID, i.AccountLogin, i.CreatedAt); err != nil {
			return err
		}
	}
	for _, r := range dump.Repositories {
		if _, err := tx.Exec(ctx, `
			insert into repositories (installation_id, github_id, full_name, private)
			select id, $2, $3, $4 from installations where github_id = $1
			on conflict (github_id) do update
			set installation_id = excluded.installation_id,
			    full_name = excluded.full_name,
			    private = excluded.private`,
			r.InstallationGitHubID, r.GitHubID, r.FullName, r.Private); err != nil {
			return err
		}
	}
	for _, g := range dump.Groups {
		if _, err := tx.Exec(ctx, `
			insert into agent_groups (user_id, name, created_at)
			select id, $2, $3 from users u
			where u.github_id = $1
			  and not exists (select 1 from agent_groups x where x.user_id = u.id and lower(x.name) = lower($2))`,
			g.UserGitHubID, g.Name, g.CreatedAt); err != nil {
			return err
		}
	}
	for _, a := range dump.Agents {
		if a.MaxJobs <= 0 {
			a.MaxJobs = 1
		}
		if a.Source == "" {
			a.Source = "user"
		}
		if _, err := tx.Exec(ctx, `
			insert into agents (user_id, name, labels, source, os, arch, max_jobs, created_at, revoked_at)
			select id, $2, $3, $4, $5, $6, $7, $8, now() from users u
			where u.github_id = $1
			  and not exists (select 1 from agents x where x.user_id = u.id and x.name = $2)`,
			a.UserGitHubID, a.Name, a.Labels, a.Source, a.OS, a.Arch, a.MaxJobs, a.CreatedAt); err != nil {
			return err
		}
	}
	for _, c := range dump.CloudAccounts {
		if _, err := tx.Exec(ctx, `
			insert into cloud_accounts (user_id, provider, name, project, zone, machine_type, image, credentials_ciphertext, revoked_at)
			select id, $2, $3, $4, $5, $6, $7, ''::bytea, now() from users u
			where u.github_id = $1
			  and not exists (select 1 from cloud_accounts x where x.user_id = u.id and x.name = $3)`,
			c.UserGitHubID, c.Provider, c.Name, c.Project, c.Zone, c.MachineType, c.Image); err != nil {
			return err
		}
	}
	for _, a := range dump.Audit {
		if _, err := tx.Exec(ctx, `
			insert into audit_events (user_id, action, subject, created_at)
			select id, $2, $3, $4 from users u
			where u.github_id = $1
			  and not exists (
				select 1 from audit_events e
				where e.user_id = u.id and e.action = $2 and e.subject = $3 and e.created_at = $4)`,
			a.UserGitHubID, a.Action, a.Subject, a.CreatedAt); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
