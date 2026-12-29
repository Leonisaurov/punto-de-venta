import { svelte } from "@sveltejs/vite-plugin-svelte";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig } from "vite";

const webRoot = fileURLToPath(new URL(".", import.meta.url));

export default defineConfig({
	base: "/",
	plugins: [svelte()],
	build: {
		target: "es2020",
		modulePreload: { polyfill: false },
		rollupOptions: {
			input: {
				index: resolve(webRoot, "index.html"),
				synthetic: resolve(webRoot, "synthetic.html"),
			},
		},
		outDir: "dist/site",
		emptyOutDir: true,
	},
});
