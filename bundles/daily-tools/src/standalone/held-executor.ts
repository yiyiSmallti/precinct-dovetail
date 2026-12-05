import type { Worker, WorkerOptions } from '../app/agents.ts'
import type { Ticket, AssessmentOutcome } from '../core/index.ts'
import { ticketExecution } from '../executor/shared.ts'

/** Index owns conversations; the host owns worker tasks and their durable launch queue. */
export class HeldExecutor implements Worker {
  constructor(private readonly host: WorkerOptions) {}
  capabilities(values: ReadonlySet<string>) {
    if (values.has('task.local')) this.host.health.set({state:'ready',detail:'宿主执行本地任务'})
    else this.held()
  }
  prepare(ticket: Ticket, outcome: Extract<AssessmentOutcome, {kind:'accept'}>) {
    return {...ticket, execution: ticketExecution(ticket, outcome, this.host.store.settings(), this.host.machine.stateDir)}
  }
  private held() { this.host.health.set({state:'paused',detail:'宿主未声明 task.local，任务等待可用执行者'}) }
  start() { this.held() }
  deliver() { this.held() }
  stop() {}
  install() {}
  resume() {}
  activeCount() { return 0 }
  dispose() {}
  async shutdown() {}
}
