package engine
import "testing"
func TestRedwoodRecalibration(t *testing.T){
 if Tier2MinTermBlocks(20000)!=30240||Tier3MinTermBlocks(20000)!=120960||UnbondingBlocksFor(20000)!=30240{t.Fatal("20s")}
 if Tier2MinTermBlocks(500)!=1209600||Tier3MinTermBlocks(500)!=4838400||UnbondingBlocksFor(500)!=1209600{t.Fatal("500ms")}
 if BondTierAt(100000,30240,20000)!=2||BondTierAt(100000,30240,500)!=1||BondTierAt(100000,1209600,500)!=2{t.Fatal("tier duration")}
 if BondTierAt(1000000,4838400,500)!=3{t.Fatal("tier3")}}
