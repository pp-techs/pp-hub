-- Logto -> console migration, step 5: verify after pp-hub runs on the console. Read-only; run it
-- after the first people have signed in, and again at the end of the first day.
--
--   psql "$HUB_DB" -v old_iss="'https://auth.example.com/oidc'" -f 05-verify.sql
\set ON_ERROR_STOP on
\pset null '(null)'

\echo '== 1. accounts still on the old issuer (have not signed in through the console yet)'
select count(*) filter (where u.oidc_iss = :old_iss) as still_old,
       count(*) filter (where u.oidc_iss <> :old_iss) as moved
from migration.users_before b join users u on u.id = b.id where b.oidc_iss = :old_iss;

\echo '== 2. DUPLICATES: accounts created since the snapshot for an address that already had one (case mismatch)'
select n.email as new_account, b.email as existing_account, n.created_at
from users n
join migration.users_before b on lower(b.email) = lower(n.email) and b.id <> n.id
where n.created_at > (select taken_at from migration.snapshot_info);

\echo '== 3. spaces that were linked before and are unlinked now (mirroring stopped; members kept)'
select s.id, s.name from spaces s join migration.spaces_before b on b.id = s.id
where b.idp_org_id is not null and s.idp_org_id is null;

\echo '== 4. SPACES CREATED since the snapshot (expected only for organizations that had no space before)'
select s.id, s.name, s.idp_org_id, s.created_at from spaces s
where s.created_at > (select taken_at from migration.snapshot_info) and s.kind = 'org';

\echo '== 5. MEMBERS LOST since the snapshot'
select s.name as space, u.email
from migration.space_members_before b
join spaces s on s.id = b.space_id join users u on u.id = b.user_id
where not exists (select 1 from space_members m where m.space_id = b.space_id and m.user_id = b.user_id)
order by 1, 2;

\echo '== 6. GROUP MEMBERSHIPS LOST since the snapshot (people removed from a space lose these)'
select g.name as grp, s.name as space, u.email
from migration.group_members_before b
join groups g on g.id = b.group_id join spaces s on s.id = g.space_id join users u on u.id = b.user_id
where not exists (select 1 from group_members m where m.group_id = b.group_id and m.user_id = b.user_id)
order by 2, 1, 3;

\echo '== 7. departures recorded since the snapshot (handover pending in the space admin screen)'
select s.name as space, u.email, d.source, d.detected_at, d.resolved_at
from space_departures d join spaces s on s.id = d.space_id join users u on u.id = d.user_id
where d.detected_at > (select taken_at from migration.snapshot_info) order by d.detected_at;

\echo '== 8. identities adopted by e-mail since the snapshot'
select count(*) from security_events
where kind = 'identity_adopted' and created_at > (select taken_at from migration.snapshot_info);
