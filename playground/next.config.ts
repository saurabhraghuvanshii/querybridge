import path from "node:path";
import type { NextConfig } from "next";

const config: NextConfig = {
  // The SDK is a file: dependency outside this folder.
  turbopack: { root: path.join(import.meta.dirname, "..") },
  // `next dev` would otherwise write an AGENTS.md next to the project's own.
  agentRules: false,
  experimental: { agentUpgrade: false },
  poweredByHeader: false,
  reactStrictMode: true,
};

export default config;
