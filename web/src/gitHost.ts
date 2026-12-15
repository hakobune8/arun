import { createContext } from 'react'

export const GitHost = createContext<'GitHub' | 'Gitea'>('GitHub')
