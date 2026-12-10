import { useState } from 'react'
import type { ReactNode } from 'react'
import { NavLink, Outlet, useNavigate } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { Activity, BookOpen, Boxes, KeyRound, LogOut, Menu, Moon, Rocket, ScrollText, Server, Settings, Sun, SunMoon, UserCog, Users, X } from 'lucide-react'
import { api, MOCK } from '../api/client'
import { qk, useInfo } from '../api/hooks'
import { useAuth } from '../auth'
import { useTheme } from '../theme'
import { Logo } from './Logo'

export function Layout() {
  const { me, can } = useAuth()
  const user = me.user
  const [theme, cycleTheme] = useTheme()
  const [open, setOpen] = useState(false)
  const info = useInfo()
  const qc = useQueryClient()
  const navigate = useNavigate()

  const logout = async () => {
    try {
      await api.logout()
    } finally {
      qc.clear()
      qc.setQueryData(qk.me, null)
      navigate('/login')
    }
  }

  const link = (to: string, icon: ReactNode, label: string) => (
    <NavLink to={to} className={({ isActive }) => `nav-link ${isActive ? 'active' : ''}`} onClick={() => setOpen(false)}>
      {icon}
      <span>{label}</span>
    </NavLink>
  )

  const ThemeIcon = theme === 'light' ? Sun : theme === 'dark' ? Moon : SunMoon
  const showInstall = can('catalog.read') || can('deployments.create') || can('nodes.read')
  const showAdmin = can('users.manage') || can('settings.manage') || can('audit.read')

  return (
    <div className={`shell ${open ? 'nav-open' : ''}`}>
      <a href="#main" className="skip-link">
        Skip to content
      </a>
      <header className="topbar">
        <button className="icon-btn nav-toggle" aria-label={open ? 'Close menu' : 'Open menu'} aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? <X size={20} /> : <Menu size={20} />}
        </button>
        <span className="brand">
          <Logo size={22} /> modelbox
        </span>
      </header>
      <aside className="sidebar">
        <div className="brand brand-side">
          <Logo size={26} />
          <span>modelbox</span>
          {MOCK && <span className="badge badge-warn">mock</span>}
        </div>
        <nav className="nav" aria-label="Main">
          {link('/models', <Boxes size={18} />, 'Models')}
          {link('/keys', <KeyRound size={18} />, 'API keys')}
          {link('/usage', <Activity size={18} />, 'Usage')}
          {showInstall && <div className="nav-section">Install</div>}
          {can('catalog.read') && link('/catalog', <BookOpen size={18} />, 'Catalog')}
          {can('deployments.create') && link('/deployments', <Rocket size={18} />, 'Deployments')}
          {can('nodes.read') && link('/nodes', <Server size={18} />, 'Nodes')}
          {showAdmin && <div className="nav-section">Admin</div>}
          {can('users.manage') && link('/users', <Users size={18} />, 'Users')}
          {can('settings.manage') && link('/settings', <Settings size={18} />, 'Settings')}
          {can('audit.read') && link('/audit', <ScrollText size={18} />, 'Audit log')}
        </nav>
        <div className="sidebar-foot">
          <NavLink to="/account" className="whoami" onClick={() => setOpen(false)} title="Account">
            <span className="avatar" aria-hidden>
              {(user.name || user.email).slice(0, 1).toUpperCase()}
            </span>
            <span className="whoami-text">
              <strong className="truncate">{user.name || user.email}</strong>
              <small className="muted">{user.role}</small>
            </span>
            <UserCog size={16} className="muted" aria-hidden />
          </NavLink>
          <div className="row gap-xs">
            <button className="icon-btn" onClick={cycleTheme} aria-label={`Color theme: ${theme}. Click to change.`} title={`Theme: ${theme}`}>
              <ThemeIcon size={18} />
            </button>
            <button className="icon-btn" onClick={logout} aria-label="Log out" title="Log out">
              <LogOut size={18} />
            </button>
            {info.data && <small className="muted version">v{info.data.version}</small>}
          </div>
        </div>
      </aside>
      <div className="scrim" onClick={() => setOpen(false)} aria-hidden />
      <main className="main" id="main" tabIndex={-1}>
        <Outlet />
      </main>
    </div>
  )
}
