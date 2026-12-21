import { connection } from "next/server";
import { Playground } from "../components/Playground.tsx";
import { listUsers } from "../server/users.ts";

export default async function Page() {
  // The scripts need this request's CSP nonce, so the page cannot be prerendered.
  await connection();
  const users = listUsers();
  const [first] = users;
  return first && <Playground users={users} firstUser={first} />;
}
