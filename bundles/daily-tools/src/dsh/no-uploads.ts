/**
 * A `fileUploads` service that accepts no uploads, for profiles without DSH's Web client.
 *
 * DSH's session controller (`@deepseek-ai/dsh-api-session-controller`), which the engine needs to create and resume its
 * Sessions, injects `fileUploads`. Its only provider, `@deepseek-ai/dsh-client-file-upload`, serves an HTTP upload route
 * and so needs the Web client's connection. The daily turn process has no Web client and no uploads, so this stands in:
 * every prompt carries no upload receipts, and any receipt is unknown.
 */
import { Service, type Context } from '@deepseek-ai/cordis'

const dispose: symbol = (Symbol as { dispose?: symbol }).dispose ?? Symbol.for('Symbol.dispose')

/** The prompt binding the session controller commits; there is nothing to bind or restore. */
class Binding {
  commit(): void {}
  [dispose](): void {}
}

/** The `fileUploads` service: no receipts, no uploads. */
export class NoFileUploads extends Service {
  constructor(ctx: Context) {
    super(ctx, 'fileUploads')
  }
  registerAgentResolver(_resolve: unknown): () => void { return () => {} }
  resolve(_agent: unknown, _receiptId: string): undefined { return undefined }
  bindPrompt(_agent: unknown, receiptIds: readonly string[], _requestId: string): Binding {
    if (receiptIds.length > 0) throw new Error('file uploads are not available in this profile')
    return new Binding()
  }
  retirePrompt(_agent: unknown, _requestId: string): void {}
}

export const name = 'daily-tools-no-uploads'
export function apply(ctx: Context): void {
  ctx.plugin(NoFileUploads)
}
