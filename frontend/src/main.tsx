import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import './index.css'
import App from './App.tsx'
import './styles/module-polish.css'
import './styles/workspace.css'
import './styles/dark-modules.css'
import './styles/data-table.css'
import './styles/controls.css'

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
