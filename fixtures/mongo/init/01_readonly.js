// Read-only account for running compiled queries, like qb_readonly in
// PostgreSQL. Dev and test only; the password is a compose default.
db.getSiblingDB("admin").createUser({
  user: "qb_readonly",
  pwd: process.env.QB_READONLY_PASSWORD,
  roles: [
    { role: "read", db: "shop" },
    { role: "read", db: "lab" },
  ],
});
