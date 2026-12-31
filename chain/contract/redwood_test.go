package contract
import "testing"
func TestRedwoodRecalibration(t *testing.T){old:=BlockTimeMS;defer func(){BlockTimeMS=old}()
 BlockTimeMS=20000; if tier2MinTermBlocks()!=30240||tier3MinTermBlocks()!=120960||defaultUnbondingBlocks()!=30240{t.Fatal("20s")}
 BlockTimeMS=500; if tier2MinTermBlocks()!=1209600||tier3MinTermBlocks()!=4838400||defaultUnbondingBlocks()!=1209600{t.Fatal("500ms")}
 if bondTier(100000,30240)!=1||bondTier(100000,1209600)!=2||bondTier(1000000,4838400)!=3{t.Fatal("tier")}}
