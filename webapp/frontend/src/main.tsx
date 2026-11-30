import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '@xyflow/react/dist/style.css'
import './index.css'
import App from './App'
import ErrorBoundary, { AppFailed } from './ErrorBoundary'
import { nameProjectsBy } from './api'
import { currentProject } from './address'

// Every request names the project of the open tab's page, as its address
// says.
nameProjectsBy(currentProject)

// Each page catches what fails in it (App.tsx); this, what fails outside.
createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <ErrorBoundary fallback={(error) => <AppFailed error={error} />}>
      <App />
    </ErrorBoundary>
  </StrictMode>,
)
