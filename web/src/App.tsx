import { useEffect, useState } from 'react';
import { BrowserRouter, Navigate, Route, Routes } from 'react-router-dom';
import { fetchSession, setUnauthorizedHandler } from './api';
import type { SessionInfo } from './types';
import { Layout } from './components/Layout';
import { LoginPage } from './pages/LoginPage';
import { DashboardPage } from './pages/DashboardPage';
import { RunsPage } from './pages/RunsPage';
import { RunDetailPage } from './pages/RunDetailPage';
import { SettingsPage } from './pages/SettingsPage';

type AuthState =
  | { status: 'loading' }
  | { status: 'unauthenticated' }
  | { status: 'authenticated'; username: string };

/** Root component: restores the session from the HttpOnly cookie, then routes. */
export default function App() {
  const [auth, setAuth] = useState<AuthState>({ status: 'loading' });

  useEffect(() => {
    let cancelled = false;
    setUnauthorizedHandler(() => setAuth({ status: 'unauthenticated' }));
    fetchSession()
      .then((session) => {
        if (cancelled) return;
        if (session.authenticated) {
          setAuth({ status: 'authenticated', username: session.username ?? 'admin' });
        } else {
          setAuth({ status: 'unauthenticated' });
        }
      })
      .catch(() => {
        if (!cancelled) setAuth({ status: 'unauthenticated' });
      });
    return () => {
      cancelled = true;
      setUnauthorizedHandler(null);
    };
  }, []);

  if (auth.status === 'loading') {
    return <div className="loading">Loading AegisForge admin…</div>;
  }

  if (auth.status === 'unauthenticated') {
    return (
      <BrowserRouter>
        <Routes>
          <Route
            path="/login"
            element={
              <LoginPage
                onLoggedIn={(s: SessionInfo) =>
                  setAuth({ status: 'authenticated', username: s.username ?? 'admin' })
                }
              />
            }
          />
          <Route path="*" element={<Navigate to="/login" replace />} />
        </Routes>
      </BrowserRouter>
    );
  }

  return (
    <BrowserRouter>
      <Routes>
        <Route element={<Layout username={auth.username} onSignedOut={() => setAuth({ status: 'unauthenticated' })} />}>
          <Route path="/" element={<DashboardPage />} />
          <Route path="/runs" element={<RunsPage />} />
          <Route path="/runs/:id" element={<RunDetailPage />} />
          <Route path="/settings" element={<SettingsPage />} />
          <Route path="*" element={<Navigate to="/" replace />} />
        </Route>
      </Routes>
    </BrowserRouter>
  );
}
