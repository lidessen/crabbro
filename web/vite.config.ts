import { defineConfig } from "vite";

export default defineConfig({
  plugins: [{
    name: "offline-compiler-diagnostics",
    apply: "build",
    // MeowCSS bundles Tailwind's compiler. Keep its attribution and diagnostic
    // text while omitting its outbound documentation links from desktop assets.
    transform(code, id) {
      if (!id.includes("/node_modules/tailwindcss/dist/")) return;
      return code.replace(/https:\/\/tailwindcss\.com[^\s`"'\\]*/g, "");
    },
  }],
});
