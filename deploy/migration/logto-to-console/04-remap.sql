-- Logto -> console migration, step 4: re-point spaces at the console organizations.
--
-- Dry run by default (everything is rolled back); add -v commit=1 to keep it:
--   psql "$HUB_DB" -v old_iss="'https://auth.example.com/oidc'" -f 04-remap.sql
--   psql "$HUB_DB" -v old_iss="'https://auth.example.com/oidc'" -v commit=1 -f 04-remap.sql
--
-- Run with pp-hub STOPPED (or at least before it is restarted on the console's issuer), after
-- 02-snapshot.sql. It changes only spaces.idp_org_id, detached_orgs.org_id and deletes the
-- sessions of old_iss accounts so that everybody signs in again and converges.
\set ON_ERROR_STOP on
\if :{?commit}
\else
  \set commit 0
\endif

begin;

do $$ begin
  if not exists (select 1 from migration.snapshot_info) then
    raise exception 'run 02-snapshot.sql first';
  end if;
  if exists (select 1 from migration.org_map m where m.console_org_id !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$') then
    raise exception 'org_map.console_org_id must be the console organization UUID';
  end if;
end $$;

update spaces s set idp_org_id = m.console_org_id
from migration.org_map m where s.idp_org_id = m.logto_org_id;

update detached_orgs d set org_id = m.console_org_id
from migration.org_map m where d.org_id = m.logto_org_id;

delete from sessions where user_id in (select id from users where oidc_iss = :old_iss);

\echo '== result inside this transaction'
select (select count(*) from spaces s join migration.org_map m on m.console_org_id = s.idp_org_id) as spaces_remapped,
       (select count(*) from spaces where idp_org_id is not null
          and idp_org_id !~ '^[0-9a-f]{8}-') as spaces_still_on_logto_ids,
       (select count(*) from sessions s join users u on u.id = s.user_id where u.oidc_iss = :old_iss) as old_sessions_left;

\if :commit
  commit;
  \echo 'COMMITTED'
\else
  rollback;
  \echo 'DRY RUN: rolled back. Re-run with -v commit=1 to apply.'
\endif
