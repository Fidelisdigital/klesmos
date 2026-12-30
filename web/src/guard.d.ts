export type BusyGuard = {
  readonly busy: boolean
  tryAcquire(): boolean
  release(): void
  run<T>(fn: () => Promise<T>): Promise<T | undefined>
}
export function createBusyGuard(): BusyGuard
