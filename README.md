[繁體中文](README.zh-TW.md)

# TopsailAI Agent Cluster

One place to see and steer every AI agent you run, whichever machine it works on.

## Who it is for

- **Operators** who run agents on more than one machine and need one place to watch and steer them.
- **Teams** that want starting, continuing and stopping an agent to work the same way everywhere.
- **Organisations** that do not want their day-to-day tooling tied to whichever agent product they
  happen to use today.

## The problem it solves

AI agents have become real workers. They take a task, run for a long time, produce output, and
sometimes need a nudge or a stop. But they live on many machines, and each machine has its own way of
starting them, watching them and talking to them.

The result is a familiar mess. To find out what an agent is doing, someone logs into a machine. To
check five agents, someone logs into five machines. There is no single answer to "what is my fleet
doing right now", no consistent way to give an instruction, and no shared record of what was asked
and what happened.

## Three everyday scenarios

### The morning check

An operator starts the day with a dozen agents spread over four machines. Instead of logging into
each one, they open one screen and see every agent, every session and its current state. The ones
that need attention are visible immediately, and the rest can be left alone.

### An agent that is waiting for a decision

An agent stops mid-task because it needs a choice only a person can make. The operator sees it
waiting, reads what it has produced so far, sends the answer to that exact agent, and watches the
work continue. No login, no guessing which machine, and no risk of answering the wrong agent.

### An agent that should stop, and a session that should continue

An agent has finished the useful part of its work, or has gone off track. The operator stops it and
keeps the record of what it did. Days later the same work is needed again, so the operator continues
that earlier session instead of starting from nothing.

## How a day with the product looks

```mermaid
flowchart LR
    A["Agents working on many machines"] --> B["Operator opens one screen"]
    B --> C["Every agent and its state in one list"]
    C --> D{"Anything to do?"}
    D -->|"watch"| E["Follow the output as it appears"]
    D -->|"guide"| F["Send an instruction to that agent"]
    D -->|"pause"| G["Stop the agent"]
    E --> H["Know what was asked and what happened"]
    F --> H
    G --> H
    H --> I["Continue the session later"]
```

## What makes it different

- **Open by design.** How agents are described and controlled is defined by this product from an
  operator's point of view, not copied from one agent vendor. A second agent product fits without
  reshaping everything else.
- **One vocabulary everywhere.** The same words mean the same thing on every machine, so an operator
  learns the product once.
- **Built for a fleet, not a laptop.** Many machines, many agents, long-running work and partial
  failure are the normal case, not an afterthought.
- **Honest about uncertainty.** When the product cannot be sure whether an action took effect, it
  says so instead of pretending success.
- **One machine's trouble stays there.** A problem on one machine does not take down the view of the
  others.

## See it in action

A recorded walkthrough is not published yet. When the first public demo is ready, it will be linked
here.

## Current status

In development. The product is usable today and is in active use, but it is still changing: the
design documents describe the intended behaviour and are not yet a final specification.

The first release focuses on the essentials — seeing the fleet, following output, and starting,
continuing and stopping agents. Richer fleet-wide automation is future work.

## License and contact

Released under the MIT license. See `LICENSE`.

Questions, ideas and bug reports are welcome as issues in this repository.
