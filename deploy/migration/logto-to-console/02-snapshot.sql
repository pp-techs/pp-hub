-- Logto -> console migration, step 2: snapshot everything the cutover can change.
--
-- Run once, right before cutover and after a pg_dump. Fails if a snapshot already exists, so it
-- can never be overwritten by a later run. 06-rollback.sql restores from these tables.
\set ON_ERROR_STOP on
begin;

create table migration.snapshot_info as select now() as taken_at;
create table migration.users_before          as select id, oidc_iss, oidc_sub, email, email_verified, suspended_at from users;
create table migration.spaces_before         as select id, idp_org_id from spaces;
create table migration.space_members_before  as select * from space_members;
create table migration.group_members_before  as select * from group_members;
create table migration.detached_orgs_before  as select * from detached_orgs;

select (select count(*) from migration.users_before) as users,
       (select count(*) from migration.spaces_before) as spaces,
       (select count(*) from migration.space_members_before) as space_members,
       (select count(*) from migration.group_members_before) as group_members;

commit;
