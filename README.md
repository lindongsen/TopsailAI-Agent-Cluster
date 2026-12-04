# TopsailAI Agent Cluster

One place to see and steer every AI agent you run, no matter which machine it lives on.

---

## English

### The problem

AI agents have become real workers: they take a task, run for a long time, produce
output, and sometimes need a nudge or a stop. But they run on many machines, and each
machine has its own way of starting them, watching them and talking to them.

The result is a familiar mess. To find out what an agent is doing, someone logs into a
machine. To check five agents, someone logs into five machines. There is no single
answer to "what is my fleet doing right now", no consistent way to give an instruction,
and no shared record of what was asked and what happened.

### What this product is

TopsailAI Agent Cluster is a control plane for AI agents across machines. It gives one
operator a single view of every agent in the fleet, and a single way to act on any of
them.

It is deliberately not tied to one agent product. TopsailAI is the first agent runtime it
supports, not the definition of the product. Supporting a different runtime is a matter
of connecting it, not of rebuilding the control plane.

### Who it is for

- **Operators** who run agents on more than one machine and need one place to watch and
  steer them.
- **Teams** that want a consistent way to start, resume and stop agents instead of a
  different habit per machine.
- **Organisations** that do not want their operations tooling to depend on whichever
  agent product they happen to use today.

### What you can do

- **See the whole fleet at once.** Every machine, every agent, every session, in one
  list, with its current state.
- **Follow what an agent is producing.** Watch an agent's output as it happens, instead
  of waiting for it to finish and then hunting for a log.
- **Start, resume and stop agents.** The three everyday actions, available for any agent
  in the fleet, from one console.
- **Send an instruction to a specific agent.** Reach the agent you mean, on the machine
  it runs on, without logging in there.
- **Know what was asked and what happened.** Instructions and their outcomes are
  recorded, so a question about the past has an answer.
- **Keep one machine's trouble from spreading.** A problem on one machine does not take
  down the view of the others.

### How it is organised

Three parts, each with one clear job:

- **The control centre** keeps the fleet-wide picture. It records what each machine
  reports and answers the operator's questions. It never runs an agent itself.
- **The machine side** runs on each machine. It is the only part that actually starts,
  stops and observes agents, and it reports what it sees upward.
- **The operator console** is where a person works: the fleet view, the instructions,
  the output. It is a separate tool, so it can sit on a laptop while the fleet runs
  elsewhere.

The separation is the point. The control centre does not need to know how any particular
agent product works, so adding a new agent product never means changing the control
centre, the stored records or the operator's habits.

### What makes it different

- **Open by design.** The way agents are described and controlled is defined by this
  product, from an operator's point of view, not copied from one agent vendor. A second
  agent product fits without reshaping everything else.
- **One vocabulary everywhere.** The same words mean the same thing on every machine, so
  an operator learns the product once.
- **Built for a fleet, not a laptop.** Multiple machines, multiple agents, long-running
  work and partial failure are the normal case, not an afterthought.
- **Honest about uncertainty.** When the product cannot be sure whether an action took
  effect, it says so instead of pretending success.

### Current status

The product works and is in active use, but it is still under development. The design
documents describe the intended behaviour and are not yet a final specification, so
details may change as the product matures.

The first release focuses on the essentials: seeing the fleet, following output, and
starting, resuming and stopping agents. Richer fleet-wide automation is future work.

### Where to learn more

The product itself lives in `src/topsailai_agent_cluster/`. Its own README explains how
to get it running and how to use it day to day, and the documents under
`src/topsailai_agent_cluster/docs/` describe the intended behaviour in detail.

### License

MIT. See `LICENSE`.

---

## 繁體中文

### 我們想解決的問題

AI 代理已經成為真正的工作者：它們接下任務、長時間執行、產出結果，有時需要提醒，有時
需要停下來。但它們散落在許多機器上，而每台機器都有自己的啟動方式、觀察方式和溝通方式。

結果就是一個大家都很熟悉的亂象。想知道某個代理在做什麼，得登入某台機器；想確認五個代理，
就得登入五台機器。「我現在整個機隊到底在做什麼」這個問題沒有單一答案，下達指令沒有共同
做法，誰要求了什麼、後來發生什麼，也沒有共同的紀錄。

### 這個產品是什麼

TopsailAI Agent Cluster 是一套跨機器的 AI 代理控制平台。它讓一位操作者用同一個畫面看到
機隊裡的每一個代理，也用同一種方式對任何一個代理採取行動。

它刻意不綁定單一代理產品。TopsailAI 是它支援的第一個代理執行環境，而不是這個產品的定義。
要支援另一種執行環境，是把對方接進來，而不是把整個控制平台重做一遍。

### 這個產品給誰用

- **操作者**：代理跑在一台以上的機器上，需要一個地方同時觀察與指揮。
- **團隊**：希望啟動、接續、停止代理有一致的做法，而不是每台機器一套習慣。
- **組織**：不希望自己的維運工具，被今天剛好採用的某個代理產品綁死。

### 你可以做什麼

- **一次看到整個機隊。** 每一台機器、每一個代理、每一個工作階段，都在同一份清單裡，並
  附上目前狀態。
- **跟著看代理正在產出什麼。** 代理一邊跑，你就一邊看，不必等它結束再去翻紀錄。
- **啟動、接續、停止代理。** 三個日常動作，機隊裡任何一個代理都能從同一個介面完成。
- **對指定的代理下達指令。** 直接找到你要的那個代理，在它所在的機器上生效，不必登入那台
  機器。
- **知道要求了什麼、後來怎麼了。** 指令與結果都會留下紀錄，事後追問有答案。
- **不讓一台機器的問題擴散。** 某一台機器出狀況，不會讓其他機器的畫面一起消失。

### 它是怎麼組成的

三個部分，各自只有一個清楚的職責：

- **控制中心** 掌握整個機隊的樣貌。它記錄每台機器回報的內容，並回答操作者的問題。它自己
  從不執行代理。
- **機器端** 跑在每一台機器上。只有它真正啟動、停止與觀察代理，並把看到的狀況往上回報。
- **操作介面** 是人工作的地方：機隊畫面、指令、輸出。它是一個獨立的工具，因此可以放在
  筆記型電腦上，而機隊在別處執行。

這樣切開正是重點。控制中心不需要知道任何特定代理產品怎麼運作，所以新增一種代理產品時，
控制中心、既有的紀錄、以及操作者的使用習慣，都不必跟著改。

### 它和別的做法有什麼不同

- **從設計上就是開放的。** 代理怎麼被描述、怎麼被控制，是由這個產品站在操作者的角度自己
  定義的，不是照抄某一家代理廠商。第二種代理產品可以直接接上，不必把其他部分重新塑形。
- **到處都用同一套說法。** 同樣的詞在每台機器上代表同樣的意思，操作者只需要學一次。
- **為機隊而做，不是為單機而做。** 多台機器、多個代理、長時間執行、部分失敗，都是常態，
  不是事後補救。
- **對不確定誠實。** 當產品無法確定某個動作是否真的生效，它會直接說不確定，而不是假裝
  成功。

### 目前狀態

產品已經可用，也已經在實際使用中，但仍持續開發。設計文件描述的是預期的行為，還不是最終
規格，因此細節可能隨著產品成熟而調整。

第一版聚焦在最必要的事情上：看見機隊、跟著看輸出、啟動／接續／停止代理。更完整的機隊自動
化，是後續的工作。

### 想進一步了解

產品本身位於 `src/topsailai_agent_cluster/`。它自己的 README 說明怎麼把它跑起來、以及
日常怎麼使用，`src/topsailai_agent_cluster/docs/` 下的文件則詳細描述預期的行為。

### 授權

MIT，請見 `LICENSE`。
