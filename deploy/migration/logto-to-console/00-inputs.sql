-- Logto -> pp-cloud-console migration, step 0: input tables.
--
-- Run on the pp-hub database. The three tables are filled by the operator from CSV files
-- (see docs/migration-logto-to-console.md); nothing here touches pp-hub's own tables.
--
--   psql "$HUB_DB" -f 00-inputs.sql
--   \copy migration.org_map          from org_map.csv          csv header
--   \copy migration.console_users    from console_users.csv    csv header
--   \copy migration.console_members  from console_members.csv  csv header
\set ON_ERROR_STOP on

create schema if not exists migration;

-- One row per pp-hub space that mirrors a Logto organization: the Logto organization id
-- (spaces.idp_org_id today) and the UUID of the organization created for it in the console.
create table if not exists migration.org_map (
  logto_org_id   text primary key,
  console_org_id text not null unique
);

-- Every console account: select email, email_verified, status from users
create table if not exists migration.console_users (
  email          text primary key,
  email_verified boolean not null,
  status         text not null
);

-- Every membership of an active console organization:
--   select o.id, u.email, m.role from memberships m
--   join users u on u.id = m.user_id join organizations o on o.id = m.organization_id
--   where o.status = 'active'
create table if not exists migration.console_members (
  console_org_id text not null,
  email          text not null,
  role           text not null,
  primary key (console_org_id, email)
);
