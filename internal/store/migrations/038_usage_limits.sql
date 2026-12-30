-- What a build cost beside its machine: package_bytes are its stored packages, also after they expired, and sent_bytes is what its runner says the machine sent, or 0 when it said nothing.
alter table builds add column if not exists package_bytes bigint not null default 0;
alter table builds add column if not exists sent_bytes bigint not null default 0;
update builds b set package_bytes = a.size
from (select build_id, sum(size)::bigint as size from build_artifacts where not pending group by build_id) a
where a.build_id = b.id and b.package_bytes = 0;

-- Downloads of packages for each month. served_bytes went through the control plane and are measured. linked_bytes are the sizes of the packages that links to the bucket were made for, so they are an estimate.
create table if not exists package_downloads (
    workspace_id bigint not null references workspaces (id) on delete cascade,
    month date not null,
    served_bytes bigint not null default 0,
    linked_bytes bigint not null default 0,
    primary key (workspace_id, month)
);
