import { mount } from "svelte";
import Synthetic from "./Synthetic.svelte";
import "./synthetic.css";

const target = document.getElementById("app");
if (!target) {
	throw new Error("No se encontró el contenedor de la aplicación.");
}

mount(Synthetic, { target });
