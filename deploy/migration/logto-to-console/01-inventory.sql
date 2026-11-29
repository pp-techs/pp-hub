-- Logto -> console migration, step 1: read-only inventory of what is on Logto today.
--
--   psql "$HUB_DB" -v old_iss="'https://auth.example.com/oidc'" -f 01-inventory.sql
--
-- old_iss is the PP_OIDC_ISSUER pp-hub runs with now (quote it as shown). Nothing is changed.
\set ON_ERROR_STOP on
\pset null '(null)'

\echo '== 1. accounts by issuer (only old_iss accounts migrate; others are test data or guests)'
select oidc_iss, kind, count(*) as users,
       count(*) filter (where suspended_at is not null) as suspended,
       count(*) filter (where not email_verified) as unverified
from users group by 1, 2 order by 3 desc limit 15;

\echo '== 2. spaces: what mirrors a Logto organization'
select kind, (idp_org_id is not null) as linked, count(*) from spaces group by 1, 2 order by 1, 2;

\echo '== 3. linked spaces with members, admins and content (the ones that need a console organization)'
select s.id as space_id, s.name, s.idp_org_id as logto_org_id,
       (select count(*) from space_members m where m.space_id = s.id) as members,
       (select count(*) from group_members gm join groups g on g.id = gm.group_id
         where g.space_id = s.id and g.is_admin) as admins,
       (select count(*) from nodes n where n.space_id = s.id) as nodes
from spaces s where s.idp_org_id is not null order by nodes desc;

\echo '== 4. deleted-here organizations (detached_orgs): need the same mapping, or can be dropped'
select d.org_id, d.detached_at from detached_orgs d order by 2 desc;

\echo '== 5. DANGER: stored e-mail is not lower case. pp-hub matches an existing account by exact e-mail,'
\echo '==    so the console account must be created with exactly this spelling or a duplicate account appears.'
select email, oidc_iss from users where oidc_iss = :old_iss and email <> lower(email) order by email;

\echo '== 6. DANGER: two accounts that differ only by case (the console allows one)'
select lower(email) as email, count(*) from users where oidc_iss = :old_iss group by 1 having count(*) > 1;

\echo '== 7. accounts that must exist in the console before cutover, most recently active first'
select u.email, u.is_admin as instance_admin, u.suspended_at is not null as suspended, u.last_seen,
       (select count(*) from space_members m join spaces s on s.id = m.space_id
         where m.user_id = u.id and s.idp_org_id is not null) as org_spaces
from users u where u.oidc_iss = :old_iss and u.kind = 'member' order by u.last_seen desc nulls last;

\echo '== 8. live sessions of those accounts (deleted at cutover so everyone signs in again)'
select count(*) from sessions s join users u on u.id = s.user_id
where u.oidc_iss = :old_iss and s.expires_at > now();

\echo '== 9. personal access tokens (unaffected) and OAuth-connected agents (must reconnect)'
select purpose, count(*) from agent_tokens where expires_at > now() group by 1;
