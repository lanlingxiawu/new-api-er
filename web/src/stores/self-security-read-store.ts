import { create } from 'zustand'
import { persist } from 'zustand/middleware'

export interface SelfSecurityReadCursor {
  updatedAt: number
  alertId: number
}

interface SelfSecurityReadState {
  cursors: Record<number, SelfSecurityReadCursor>
  markRead: (userID: number, cursor: SelfSecurityReadCursor) => void
}

export const useSelfSecurityReadStore = create<SelfSecurityReadState>()(
  persist(
    (set) => ({
      cursors: {},
      markRead: (userID, cursor) => {
        if (
          userID <= 0 ||
          cursor.updatedAt <= 0 ||
          cursor.alertId <= 0 ||
          !Number.isInteger(cursor.updatedAt) ||
          !Number.isInteger(cursor.alertId)
        ) {
          return
        }
        set((state) => {
          const current = state.cursors[userID]
          if (
            current &&
            (current.updatedAt > cursor.updatedAt ||
              (current.updatedAt === cursor.updatedAt &&
                current.alertId >= cursor.alertId))
          ) {
            return state
          }
          return {
            cursors: { ...state.cursors, [userID]: cursor },
          }
        })
      },
    }),
    {
      name: 'self-security-read-storage',
      partialize: (state) => ({ cursors: state.cursors }),
    }
  )
)
