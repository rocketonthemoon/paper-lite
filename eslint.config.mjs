import tseslint from "typescript-eslint";

// The code is TypeScript that Node and Vite run without a build step: only erasable syntax (see migration.md).
// tsc (npm run typecheck) checks types and undefined names; ESLint adds the rules below.
const rules = {
  "no-redeclare": "off",
  "@typescript-eslint/no-redeclare": "error",
  "@typescript-eslint/no-unused-vars": ["error", { caughtErrors: "none", argsIgnorePattern: "^_" }],
  "no-dupe-keys": "error",
  "no-constant-condition": ["error", { checkLoops: false }],
};

export default [
  {
    ignores: ["node_modules/**", "data/**", "public/**", "**/graft/**"],
  },
  {
    files: ["server/**/*.ts", "shared/**/*.ts", "scripts/**/*.ts", "test/**/*.ts", "ui/src/**/*.ts", "ui/vite.config.ts"],
    ignores: ["**/*.d.ts"],
    languageOptions: {
      ecmaVersion: 2024,
      sourceType: "module",
      parser: tseslint.parser,
    },
    plugins: { "@typescript-eslint": tseslint.plugin },
    rules,
  },
  {
    // This file: plain JS, so ESLint can load it without a TypeScript loader.
    files: ["eslint.config.mjs"],
    languageOptions: { ecmaVersion: 2024, sourceType: "module" },
    rules: { "no-unused-vars": "error", "no-undef": "off" },
  },
];
