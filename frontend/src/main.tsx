import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";
import { AuthProvider } from "./auth";
import { ThemeProvider } from "./theme-context";
import { TimeProvider } from "./timezone-context";
import { App } from "./App";
import { globalCss } from "./global-css";

// Body background is owned by applyTheme (theme.ts) so it follows the mode.
const style = document.createElement("style");
style.textContent = globalCss;
document.head.appendChild(style);

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <BrowserRouter>
      <ThemeProvider>
        <TimeProvider>
          <AuthProvider>
            <App />
          </AuthProvider>
        </TimeProvider>
      </ThemeProvider>
    </BrowserRouter>
  </StrictMode>,
);
