-- Synthetic table for adapter conformance: one column per type, and values
-- on which query languages tend to disagree (nulls, text that looks like
-- code, 64-bit sums, decimals, instants around a day boundary).
CREATE SCHEMA lab;
CREATE TYPE lab.grade AS ENUM ('low', 'mid', 'high');
CREATE TABLE lab.samples (
  id         bigint PRIMARY KEY,
  tenant_id  text NOT NULL,
  parent_id  bigint,
  label      text,
  qty        bigint,
  price      numeric(20,4),
  ratio      double precision,
  flag       boolean,
  day        date,
  seen_at    timestamptz,
  grade      lab.grade,
  local_at   timestamp,
  tod        time,
  span       interval,
  uid        uuid,
  doc        jsonb,
  raw        bytea,
  tags       text[],
  UNIQUE (tenant_id, id),
  FOREIGN KEY (tenant_id, parent_id) REFERENCES lab.samples (tenant_id, id)
);
INSERT INTO lab.samples (id, tenant_id, parent_id, label, qty, price, ratio, flag, day, seen_at, grade) VALUES
  (1,  'alpha_outfitters', NULL, 'plain',          5,    10.5000,  0.5,   true,  '2026-03-01', '2026-03-01T00:00:00Z',     'low'),
  (2,  'alpha_outfitters', 1,    '$label',         -3,   -0.0100,  -1.25, false, '2026-02-28', '2026-02-28T18:29:59.999Z', 'mid'),
  (3,  'alpha_outfitters', 1,    '$$p1',           0,    0.0000,   0,     NULL,  '2026-03-01', '2026-02-28T18:30:00Z',     'high'),
  (4,  'alpha_outfitters', 2,    'a.b*c',          NULL, NULL,     NULL,  true,  NULL,         NULL,                       NULL),
  (5,  'alpha_outfitters', 2,    'aXbbc',          9223372036854775807, 9999999999999999.9999, 1e300, false, '2025-12-31', '2025-12-31T23:59:59.999Z', 'low'),
  (6,  'alpha_outfitters', 5,    NULL,             9223372036854775807, 0.0001, 1e-300, NULL, '2026-01-01', '2026-01-01T00:00:00Z', 'mid'),
  (7,  'alpha_outfitters', NULL, '100%_done',      1,    2.0000,   2,     true,  '2024-02-29', '2024-02-29T12:00:00Z',     'high'),
  (8,  'alpha_outfitters', 7,    E'line\nEND',     2,    2.0,      2,     true,  '2026-03-29', '2026-03-29T01:30:00Z',     'low'),
  (9,  'alpha_outfitters', 7,    E'END\n',         3,    2.00,     3.5,   false, '2026-10-25', '2026-10-25T00:30:00Z',     'low'),
  (10, 'alpha_outfitters', 7,    '',               4,    7.7700,   4,     NULL,  '2026-10-26', '2026-10-25T01:30:00Z',     NULL),
  (11, 'alpha_outfitters', NULL, 'ÉCLAIR',         5,    7.7700,   4,     NULL,  '2026-01-05', '2026-01-04T23:00:00Z',     'high'),
  (12, 'alpha_outfitters', NULL, '\A(x)[y]{1}|^$', 6,    7.7700,   4,     NULL,  '2026-01-04', '2026-01-04T22:59:59Z',     'high'),
  (13, 'beta_books',       NULL, 'plain',          1000, 1000,     1000,  true,  '2026-03-01', '2026-03-01T00:00:00Z',     'low');
