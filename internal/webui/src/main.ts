import { mount } from "svelte";
import App from "./App.svelte";
import "./app.css";

const target = document.getElementById("app");

if (!target) {
	throw new Error("No se encontró el punto de montaje de Punto de Venta.");
}

mount(App, { target });
