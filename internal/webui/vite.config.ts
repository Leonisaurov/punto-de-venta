import { svelte } from "@sveltejs/vite-plugin-svelte";
import { defineConfig } from "vite";

export default defineConfig({
	base: "/",
	plugins: [svelte()],
	build: {
		target: "es2020",
		outDir: "dist/site",
		emptyOutDir: true,
	},
});
