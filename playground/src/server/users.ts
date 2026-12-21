import type { Principal } from "@querybridge/sdk";

/** What the browser learns about a demo user. */
export interface DemoUser {
  id: string;
  name: string;
  description: string;
}

/**
 * The only principals this playground can act for. The browser sends an ID
 * from this list, never a tenant, subject or role.
 */
const USERS: readonly (DemoUser & { principal: Principal })[] = [
  {
    id: "alice",
    name: "Alice",
    description: "analyst at Alpha Outfitters",
    principal: { tenant: "alpha_outfitters", subject: "alice@example.test", roles: ["analyst"] },
  },
  {
    id: "sam",
    name: "Sam",
    description: "support at Alpha Outfitters",
    principal: { tenant: "alpha_outfitters", subject: "sam@example.test", roles: ["support"] },
  },
  {
    id: "bea",
    name: "Bea",
    description: "analyst at Beta Books",
    principal: { tenant: "beta_books", subject: "bea@example.test", roles: ["analyst"] },
  },
  {
    id: "gus",
    name: "Gus",
    description: "no role, at Alpha Outfitters",
    principal: { tenant: "alpha_outfitters", subject: "gus@example.test" },
  },
];

export function listUsers(): DemoUser[] {
  return USERS.map(({ id, name, description }) => ({ id, name, description }));
}

export function principalOf(id: string): Principal | undefined {
  return USERS.find((u) => u.id === id)?.principal;
}
