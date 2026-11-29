-- Logto -> console migration, rollback of the database half (step 6). Use together with putting
-- the old PP_OIDC_* / PP_IDP_* values back and pointing pp-hub at Logto again.
--
-- Dry run by default; add -v commit=1 to apply. Run with pp-hub STOPPED.
--   psql "$HUB_DB" -f 06-rollback.sql
--
-- Restores from the 02 snapshot: account identities, space links, and the space/group
-- memberships a first console sign-in may have removed. It cannot undo: sessions deleted at
-- cutover (people sign in again), name/e-mail refreshed from the console at sign-in, or accounts
-- and spaces created after the snapshot (listed at the end for a manual decision).
\set ON_ERROR_STOP on
\if :{?commit}
\else
  \set commit 0
\endif

begin;

update users u set oidc_iss = b.oidc_iss, oidc_sub = b.oidc_sub
from migration.users_before b
where u.id = b.id and (u.oidc_iss, u.oidc_sub) is distinct from (b.oidc_iss, b.oidc_sub);

update spaces s set idp_org_id = b.idp_org_id
from migration.spaces_before b
where s.id = b.id and s.idp_org_id is distinct from b.idp_org_id;

insert into space_members
select b.* from migration.space_members_before b
where exists (select 1 from spaces where id = b.space_id) and exists (select 1 from users where id = b.user_id)
on conflict do nothing;

insert into group_members
select b.* from migration.group_members_before b
where exists (select 1 from groups where id = b.group_id) and exists (select 1 from users where id = b.user_id)
on conflict do nothing;

insert into detached_orgs
select b.* from migration.detached_orgs_before b
on conflict do nothing;

-- Departure rows recorded by the first console sign-ins are stale once membership is restored.
delete from space_departures d
where d.detected_at > (select taken_at from migration.snapshot_info) and d.resolved_at is null;

\echo '== left for a human decision: accounts and spaces created after the snapshot'
select 'account' as what, u.email as name, u.created_at from users u
where u.created_at > (select taken_at from migration.snapshot_info)
union all
select 'space', s.name, s.created_at from spaces s
where s.created_at > (select taken_at from migration.snapshot_info)
order by 3;

\if :commit
  commit;
  \echo 'COMMITTED'
\else
  rollback;
  \echo 'DRY RUN: rolled back. Re-run with -v commit=1 to apply.'
\endif
