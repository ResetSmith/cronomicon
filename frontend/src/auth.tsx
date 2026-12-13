import { createContext, useContext, useEffect, useState, type ReactNode } from "react";
import { api } from "./api/client";

// The authenticated operator (the /me payload). Kept as a stable local shape;
// the backend Identity carries these fields.
export interface Me {
  email: string;
  name?: string;
  roles?: string[];
  scopes?: string[];
  /** The caller's AD groups, as the OIDC claim gave them. Already in the /me
   *  payload (auth.Identity.Groups) — declared here so a surface that has to
   *  answer "is this mapping the one granting ME this role?" can (FX-9). */
  groups?: string[];
}

interface AuthState {
  me: Me | null;
  loading: boolean;
}

const AuthCtx = createContext<AuthState>({ me: null, loading: true });

export function AuthProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<AuthState>({ me: null, loading: true });

  useEffect(() => {
    let cancelled = false;
    (async () => {
      const { data, error } = await api.GET("/me");
      if (cancelled) return;
      setState({ me: error ? null : (data as unknown as Me), loading: false });
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  return <AuthCtx.Provider value={state}>{children}</AuthCtx.Provider>;
}

export const useAuth = () => useContext(AuthCtx);
