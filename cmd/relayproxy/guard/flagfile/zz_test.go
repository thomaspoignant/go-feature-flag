package flagfile_test
import ("testing";"math/rand";"time";"strings";"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile";"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine")
func TestZZ(t *testing.T){
 r:=rand.New(rand.NewSource(time.Now().UnixNano())); end:=time.Now().Add(40*time.Second)
 frag:=[]string{" ","\n","\t","#","# c\n","'","\"","{","}","[","]",",",":","- ","&a ","*a","!!str ","  ","\r\n","é","|","percentage: {old: 5}\n","---\n","state: "}
 ok,bad:=0,0; msgs:=map[string]int{}
 for time.Now().Before(end){ for n,l:=range layouts{
  c:=l.content
  for k:=0;k<1+r.Intn(3);k++{ i:=r.Intn(len(c)); switch r.Intn(3){case 0: c=c[:i]+frag[r.Intn(len(frag))]+c[i:]; case 1: c=c[:i]+c[i+1:]; case 2: j:=strings.LastIndex(c[:i],"\n")+1; c=c[:j]+frag[r.Intn(len(frag))]+c[j:]}}
  for _,rule:=range []string{l.rule}{
  out,err:=flagfile.Apply([]byte(c),l.format,"f",rule,ramping(5))
  if err!=nil{bad++; m:=err.Error(); if strings.Contains(m,"edited safely")||strings.Contains(m,"locate"){ if msgs[m]==0 && len(msgs)<12 {t.Logf("%s: %v\n%s",n,err,c)}; msgs[m]++}; continue}
  ok++
  _,err=flagfile.Apply(out,l.format,"f",rule,state(engine.StatusRolledBack))
  if err!=nil{ msgs["2nd "+err.Error()]++; if msgs["2nd "+err.Error()]==1 {t.Logf("second: %s %v\n%s\n=====\n%s",n,err,c,out)}}
 }}}
 t.Log(ok,bad,msgs)
}
