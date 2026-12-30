export type StoredWallet = { v: number; address: string; publicKey: string; salt: string; iv: string; ciphertext: string }
export type Session = { address: string; publicKey: string; privateKey: CryptoKey }
export function createWallet(password: string): Promise<{ stored: StoredWallet; session: Session }>
export function unlockWallet(stored: StoredWallet, password: string): Promise<Session>
export function signTx(session: Session, messageType: string, msg: Record<string, unknown>, createdHeight: number, fee?: number): Promise<Record<string, unknown>>
export function addressOf(publicKeyRaw: Uint8Array): Promise<string>
export function txSignBytes(a: Record<string, unknown>): Uint8Array
export const hexOf: (b: ArrayBuffer | Uint8Array) => string
export const fromHex: (h: string) => Uint8Array
