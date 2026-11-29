-- Logto -> console migration, step 3: preflight. Read-only; run until every section is empty or
-- understood. It answers "what happens to each person the first time they sign in through the
-- console", using the three input tables of 00-inputs.sql.
--
--   psql "$HUB_DB" -v old_iss="'https://auth.example.com/oidc'" -f 03-preflight.sql
--
-- How pp-hub treats a first console sign-in (auth.resolveUser, orgsync.ReconcileUser):
--   * the account is matched by EXACT e-mail (the console must report email_verified) and its
--     identity is re-pointed; no match creates a NEW, empty account;
--   * for every linked space the person belongs to: console org lists them -> role is applied;
--     console org exists but does not list them -> they are REMOVED from the space and lose their
--     group memberships; console org unknown -> the space is unlinked and kept.
\set ON_ERROR_STOP on
\pset null '(null)'

\echo '== A. input sanity (all three must be non-empty)'
select (select count(*) from migration.org_map) as org_map,
       (select count(*) from migration.console_users) as console_users,
       (select count(*) from migration.console_members) as console_members;

\echo '== B. linked spaces WITHOUT a mapping: on first sign-in they are unlinked (members keep access, mirroring stops)'
select s.id as space_id, s.name, s.idp_org_id as logto_org_id,
       (select count(*) from space_members m where m.space_id = s.id) as members
from spaces s left join migration.org_map m on m.logto_org_id = s.idp_org_id
where s.idp_org_id is not null and m.console_org_id is null;

\echo '== C. mapped spaces: the mapping must point at an organization that has members in the console'
select m.logto_org_id, m.console_org_id,
       (select count(*) from migration.console_members c where c.console_org_id = m.console_org_id) as console_members
from migration.org_map m
where not exists (select 1 from spaces s where s.idp_org_id = m.logto_org_id)
   or not exists (select 1 from migration.console_members c where c.console_org_id = m.console_org_id);

\echo '== D. PEOPLE WHO WOULD BE REMOVED from a mapped space at their first sign-in'
\echo '==    CASE MISMATCH = account exists in the console under another spelling: adoption would fail'
select s.name as space, u.email,
       case when exists (select 1 from migration.console_members c
                         where c.console_org_id = m.console_org_id and lower(c.email) = lower(u.email))
            then 'CASE MISMATCH' else 'NOT IN CONSOLE ORG' end as problem
from spaces s
join migration.org_map m on m.logto_org_id = s.idp_org_id
join space_members sm on sm.space_id = s.id
join users u on u.id = sm.user_id and u.kind = 'member' and u.oidc_iss = :old_iss
where not exists (select 1 from migration.console_members c
                  where c.console_org_id = m.console_org_id and c.email = u.email)
order by 1, 3, 2;

\echo '== E. ROLE CHANGES at first sign-in (hub admin = member of the space Admin group)'
select s.name as space, u.email,
       case when hub_admin then 'admin' else 'member' end as hub_role,
       c.role as console_role,
       case when hub_admin then 'DEMOTED' else 'PROMOTED' end as effect
from spaces s
join migration.org_map m on m.logto_org_id = s.idp_org_id
join space_members sm on sm.space_id = s.id
join users u on u.id = sm.user_id and u.kind = 'member' and u.oidc_iss = :old_iss
join migration.console_members c on c.console_org_id = m.console_org_id and c.email = u.email
cross join lateral (select exists (select 1 from group_members gm join groups g on g.id = gm.group_id
                                   where g.space_id = s.id and g.is_admin and gm.user_id = u.id) as hub_admin) a
where (a.hub_admin) is distinct from (lower(c.role) = 'admin')
order by 1, 5, 2;

\echo '== F. SPACES THAT WOULD END UP WITH NO ADMIN (hub admins demoted, no console admin among current admins)'
select s.name as space,
       (select count(*) from group_members gm join groups g on g.id = gm.group_id
         where g.space_id = s.id and g.is_admin) as hub_admins,
       (select count(*) from migration.console_members c
         where c.console_org_id = m.console_org_id and lower(c.role) = 'admin') as console_admins
from spaces s join migration.org_map m on m.logto_org_id = s.idp_org_id
where (select count(*) from migration.console_members c
        where c.console_org_id = m.console_org_id and lower(c.role) = 'admin') = 0;

\echo '== G. ACCOUNTS WITH NO CONSOLE ACCOUNT: cannot sign in after cutover (and their personal space is stranded)'
select u.email, u.last_seen, u.suspended_at is not null as suspended
from users u
where u.oidc_iss = :old_iss and u.kind = 'member'
  and not exists (select 1 from migration.console_users c where lower(c.email) = lower(u.email))
order by u.last_seen desc nulls last;

\echo '== H. CASE MISMATCH outside the mapped spaces: a duplicate empty account would be created'
select u.email as hub_email, c.email as console_email
from users u join migration.console_users c on lower(c.email) = lower(u.email) and c.email <> u.email
where u.oidc_iss = :old_iss and u.kind = 'member';

\echo '== I. console accounts that pp-hub will refuse or mislabel (must be verified and active)'
select c.email, c.email_verified, c.status
from migration.console_users c join users u on u.email = c.email and u.oidc_iss = :old_iss
where not c.email_verified or c.status <> 'active';

\echo '== J. suspended in pp-hub but active in the console: the local flag wins, sign-in is refused and nothing lifts it'
\echo '==    automatically (RefreshUser only runs for a signed-in person). Suspend them in the console too, or unsuspend on purpose.'
select u.email from users u join migration.console_users c on c.email = u.email
where u.oidc_iss = :old_iss and u.suspended_at is not null and c.status = 'active';

\echo '== K. mapped spaces: detached_orgs that would block a space (should be empty)'
select d.org_id from detached_orgs d join migration.org_map m on m.logto_org_id = d.org_id
union
select d.org_id from detached_orgs d join migration.org_map m on m.console_org_id = d.org_id;
