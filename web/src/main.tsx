import React from "react";
import ReactDOM from "react-dom/client";
import "./index.css";
import { App } from "./App.js";
import { ThemeProvider } from "./theme/index.js";

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <ThemeProvider>
      <App />
    </ThemeProvider>
  </React.StrictMode>
);
