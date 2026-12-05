// One text channel. Normalization is only for whole-snapshot comparison; never
// trim a delta or deduplicate phrases. Redirected stdout is an append-only log.
export class AnswerDisplay {
  constructor(output=process.stdout){this.output=output;this.text='';}
  append(delta){this.text+=delta;this.output.write(delta);}
  snapshot(text,blocksChanged=false){
    const bodyChanged=text.trim()!==this.text.trim();
    this.text=text;
    if(!bodyChanged&&!blocksChanged)return false;
    if(this.output.isTTY){
      this.output.write('\x1b[2J\x1b[H[快照恢复：当前回答已重绘]\n'+text+'\n');
    }else if(bodyChanged){
      this.output.write('\n[快照更新：以下是当前完整回答；此前内容仍保留在输出日志中]\n'+text+'\n');
    }else{
      this.output.write('\n[结构化快照更新：以下是当前卡片；此前卡片仍保留在输出日志中]\n');
    }
    return true;
  }
}
export function stableView(value){
 if(Array.isArray(value))return value.map(stableView);
 if(value&&typeof value==='object')return Object.fromEntries(Object.keys(value).sort().map(k=>[k,stableView(value[k])]));
 return value;
}
