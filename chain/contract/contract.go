package contract

import (
	"bytes"
	"encoding/binary"
	"log"
	"math"
	"math/rand"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
)

/* This file contains the base contract implementation that overrides the basic 'transfer' functionality */

// PluginConfig: the configuration of the contract
var ContractConfig = &PluginConfig{
	Name:    "klesmos",
	Id:      1,
	Version: 1,
	SupportedTransactions: []string{
		"send", "register_creator", "post_bond", "back", "heartbeat",
		"settle", "claim_refund", "claim_bond_back",
		"klesmos_stake", "claim_fee_rewards", "begin_unstake", "claim_unstaked",
		"list_backing_receipt", "cancel_receipt_listing", "buy_backing_receipt",
		"list_stake_receipt", "cancel_stake_receipt_listing", "buy_stake_receipt",
	},
	TransactionTypeUrls: []string{
		"type.googleapis.com/types.MessageSend",
		"type.googleapis.com/types.MessageRegisterCreator",
		"type.googleapis.com/types.MessagePostBond",
		"type.googleapis.com/types.MessageBack",
		"type.googleapis.com/types.MessageHeartbeat",
		"type.googleapis.com/types.MessageSettle",
		"type.googleapis.com/types.MessageClaimRefund",
		"type.googleapis.com/types.MessageClaimBondBack",
		"type.googleapis.com/types.MessageKlesmosStake",
		"type.googleapis.com/types.MessageClaimFeeRewards",
		"type.googleapis.com/types.MessageBeginUnstake",
		"type.googleapis.com/types.MessageClaimUnstaked",
		"type.googleapis.com/types.MessageListBackingReceipt",
		"type.googleapis.com/types.MessageCancelReceiptListing",
		"type.googleapis.com/types.MessageBuyBackingReceipt",
		"type.googleapis.com/types.MessageListStakeReceipt",
		"type.googleapis.com/types.MessageCancelStakeReceiptListing",
		"type.googleapis.com/types.MessageBuyStakeReceipt",
	},
	EventTypeUrls:       nil,
	CustomStatePrefixes: [][]byte{{100}, {101}, {102}, {103}, {104}, {105}, {106}, {107}, {108}},
}

// init sets FileDescriptorProtos after ensuring .pb.go files are initialized
func init() {
	// Explicitly initialize the proto files first to ensure File_*_proto are set
	file_account_proto_init()
	file_event_proto_init()
	file_plugin_proto_init()
	file_tx_proto_init()
	file_klesmos_proto_init()

	var fds [][]byte
	// Include google/protobuf/any.proto first as it's a dependency of event.proto and tx.proto
	for _, file := range []protoreflect.FileDescriptor{
		anypb.File_google_protobuf_any_proto,
		File_account_proto, File_event_proto, File_plugin_proto, File_tx_proto, File_klesmos_proto,
	} {
		fd, _ := proto.Marshal(protodesc.ToFileDescriptorProto(file))
		fds = append(fds, fd)
	}
	ContractConfig.FileDescriptorProtos = fds
}

// Contract() defines the smart contract that implements the extended logic of the nested chain
type Contract struct {
	Config    Config
	FSMConfig *PluginFSMConfig // fsm configuration
	plugin    *Plugin          // plugin connection
	state     stateStore       // test override; nil uses plugin socket
	fsmId     uint64           // the id of the requesting fsm
}

// Genesis() implements logic to import a json file to create the state at height 0 and export the state at any height
func (c *Contract) Genesis(_ *PluginGenesisRequest) *PluginGenesisResponse {
	return &PluginGenesisResponse{} // TODO map out original token holders
}

// BeginBlock() is code that is executed at the start of `applying` the block
func (c *Contract) BeginBlock(_ *PluginBeginRequest) *PluginBeginResponse {
	return &PluginBeginResponse{}
}

// CheckTx() is code that is executed to statelessly validate a transaction
func (c *Contract) CheckTx(request *PluginCheckRequest) *PluginCheckResponse {
	// validate fee
	vals, perr := c.store().read([][]byte{KeyForFeeParams()})
	if perr != nil {
		return &PluginCheckResponse{Error: perr}
	}
	minFees := new(FeeParams)
	if err := Unmarshal(vals[string(KeyForFeeParams())], minFees); err != nil {
		return &PluginCheckResponse{Error: err}
	}
	// check for the minimum fee
	if request.Tx.Fee < minFees.SendFee {
		return &PluginCheckResponse{Error: ErrTxFeeBelowStateLimit()}
	}
	// get the message
	msg, err := FromAny(request.Tx.Msg)
	if err != nil {
		return &PluginCheckResponse{Error: err}
	}
	// handle the message
	switch x := msg.(type) {
	case *MessageSend:
		return c.CheckMessageSend(x)
	case *MessageRegisterCreator:
		return c.CheckMessageRegisterCreator(x)
	case *MessagePostBond:
		return c.CheckMessagePostBond(x)
	case *MessageBack:
		return c.CheckMessageBack(x)
	case *MessageHeartbeat:
		return c.CheckMessageHeartbeat(x)
	case *MessageSettle:
		return c.CheckMessageSettle(x)
	case *MessageClaimRefund:
		return c.CheckMessageClaimRefund(x)
	case *MessageClaimBondBack:
		return c.CheckMessageClaimBondBack(x)
	case *MessageKlesmosStake:
		return c.CheckMessageKlesmosStake(x)
	case *MessageClaimFeeRewards:
		return c.CheckMessageClaimFeeRewards(x)
	case *MessageBeginUnstake:
		return c.CheckMessageBeginUnstake(x)
	case *MessageClaimUnstaked:
		return c.CheckMessageClaimUnstaked(x)
	case *MessageListBackingReceipt:
		return c.CheckMessageListBackingReceipt(x)
	case *MessageCancelReceiptListing:
		return c.CheckMessageCancelReceiptListing(x)
	case *MessageBuyBackingReceipt:
		return c.CheckMessageBuyBackingReceipt(x)
	case *MessageListStakeReceipt:
		return c.CheckMessageListStakeReceipt(x)
	case *MessageCancelStakeReceiptListing:
		return c.CheckMessageCancelStakeReceiptListing(x)
	case *MessageBuyStakeReceipt:
		return c.CheckMessageBuyStakeReceipt(x)
	default:
		return &PluginCheckResponse{Error: ErrInvalidMessageCast()}
	}
}

// DeliverTx() is code that is executed to apply a transaction
func (c *Contract) DeliverTx(request *PluginDeliverRequest) *PluginDeliverResponse {
	// get the message
	msg, err := FromAny(request.Tx.Msg)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	// handle the message
	switch x := msg.(type) {
	case *MessageSend:
		return c.DeliverMessageSend(x, request.Tx.Fee, request.Tx.Memo)
	case *MessageRegisterCreator:
		return c.DeliverMessageRegisterCreator(x, request.Tx.Fee, request.Height)
	case *MessagePostBond:
		return c.DeliverMessagePostBond(x, request.Tx.Fee, request.Height)
	case *MessageBack:
		return c.DeliverMessageBack(x, request.Tx.Fee, request.Height)
	case *MessageHeartbeat:
		return c.DeliverMessageHeartbeat(x, request.Tx.Fee, request.Height)
	case *MessageSettle:
		return c.DeliverMessageSettle(x, request.Tx.Fee, request.Height)
	case *MessageClaimRefund:
		return c.DeliverMessageClaimRefund(x, request.Tx.Fee, request.Height)
	case *MessageClaimBondBack:
		return c.DeliverMessageClaimBondBack(x, request.Tx.Fee, request.Height)
	case *MessageKlesmosStake:
		return c.DeliverMessageKlesmosStake(x, request.Tx.Fee, request.Height)
	case *MessageClaimFeeRewards:
		return c.DeliverMessageClaimFeeRewards(x, request.Tx.Fee, request.Height)
	case *MessageBeginUnstake:
		return c.DeliverMessageBeginUnstake(x, request.Tx.Fee, request.Height)
	case *MessageClaimUnstaked:
		return c.DeliverMessageClaimUnstaked(x, request.Tx.Fee, request.Height)
	case *MessageListBackingReceipt:
		return c.DeliverMessageListBackingReceipt(x, request.Tx.Fee, request.Height)
	case *MessageCancelReceiptListing:
		return c.DeliverMessageCancelReceiptListing(x, request.Tx.Fee, request.Height)
	case *MessageBuyBackingReceipt:
		return c.DeliverMessageBuyBackingReceipt(x, request.Tx.Fee, request.Height)
	case *MessageListStakeReceipt:
		return c.DeliverMessageListStakeReceipt(x, request.Tx.Fee, request.Height)
	case *MessageCancelStakeReceiptListing:
		return c.DeliverMessageCancelStakeReceiptListing(x, request.Tx.Fee, request.Height)
	case *MessageBuyStakeReceipt:
		return c.DeliverMessageBuyStakeReceipt(x, request.Tx.Fee, request.Height)
	default:
		return &PluginDeliverResponse{Error: ErrInvalidMessageCast()}
	}
}

// EndBlock() is code that is executed at the end of 'applying' a block
func (c *Contract) EndBlock(_ *PluginEndRequest) *PluginEndResponse {
	return &PluginEndResponse{}
}

// CheckMessageSend() statelessly validates a 'send' message
func (c *Contract) CheckMessageSend(msg *MessageSend) *PluginCheckResponse {
	// check sender address
	if len(msg.FromAddress) != 20 {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	// check recipient address
	if len(msg.ToAddress) != 20 {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	// check amount
	if msg.Amount == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAmount()}
	}
	// return the authorized signers
	return &PluginCheckResponse{Recipient: msg.ToAddress, AuthorizedSigners: [][]byte{msg.FromAddress}}
}

// DeliverMessageSend() handles a 'send' message
func (c *Contract) DeliverMessageSend(msg *MessageSend, fee uint64, memo string) *PluginDeliverResponse {
	log.Printf("DeliverMessageSend called: from=%x to=%x amount=%d fee=%d", msg.FromAddress, msg.ToAddress, msg.Amount, fee)
	var (
		fromKey, toKey, feePoolKey         []byte
		fromBytes, toBytes, feePoolBytes   []byte
		fromQueryId, toQueryId, feeQueryId = rand.Uint64(), rand.Uint64(), rand.Uint64()
		from, to, feePool                  = new(Account), new(Account), new(Pool)
	)
	// calculate the from key and to key
	fromKey, toKey, feePoolKey = KeyForAccount(msg.FromAddress), KeyForAccount(msg.ToAddress), KeyForFeePool(c.Config.ChainId)
	log.Printf("Keys: fromKey=%x toKey=%x feePoolKey=%x", fromKey, toKey, feePoolKey)
	// get the from and to account
	response, err := c.plugin.StateRead(c, &PluginStateReadRequest{
		Keys: []*PluginKeyRead{
			{QueryId: feeQueryId, Key: feePoolKey},
			{QueryId: fromQueryId, Key: fromKey},
			{QueryId: toQueryId, Key: toKey},
		}})
	// check for internal error
	if err != nil {
		log.Printf("StateRead error: %v", err)
		return &PluginDeliverResponse{Error: err}
	}
	// ensure no error fsm error
	if response.Error != nil {
		log.Printf("StateRead FSM error: %v", response.Error)
		return &PluginDeliverResponse{Error: response.Error}
	}
	log.Printf("StateRead returned %d results", len(response.Results))
	// get the from bytes and to bytes
	for _, resp := range response.Results {
		log.Printf("Result QueryId=%d Entries=%d", resp.QueryId, len(resp.Entries))
		if len(resp.Entries) == 0 {
			log.Printf("WARNING: No entries for QueryId=%d", resp.QueryId)
			continue
		}
		switch resp.QueryId {
		case fromQueryId:
			fromBytes = resp.Entries[0].Value
			log.Printf("fromBytes len=%d", len(fromBytes))
		case toQueryId:
			toBytes = resp.Entries[0].Value
			log.Printf("toBytes len=%d", len(toBytes))
		case feeQueryId:
			feePoolBytes = resp.Entries[0].Value
			log.Printf("feePoolBytes len=%d", len(feePoolBytes))
		}
	}
	// convert the bytes to account structures
	if err = Unmarshal(fromBytes, from); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err = Unmarshal(toBytes, to); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err = Unmarshal(feePoolBytes, feePool); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if msg.Amount > math.MaxUint64-fee {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	amountToDeduct := msg.Amount + fee
	log.Printf("from.Amount=%d to.Amount=%d feePool.Amount=%d", from.Amount, to.Amount, feePool.Amount)
	// if the account amount is less than the amount to subtract; return insufficient funds
	if from.Amount < amountToDeduct {
		log.Printf("ERROR: Insufficient funds: from.Amount=%d amountToDeduct=%d", from.Amount, amountToDeduct)
		return &PluginDeliverResponse{Error: ErrInsufficientFunds()}
	}
	// for self-transfer, use same account data
	isSelfTransfer := bytes.Equal(fromKey, toKey)
	if isSelfTransfer {
		to = from
	}
	if feePool.Amount > math.MaxUint64-fee || (!isSelfTransfer && to.Amount > math.MaxUint64-msg.Amount) {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	// subtract from sender
	from.Amount -= amountToDeduct
	// add the fee to the 'fee pool'
	feePool.Amount += fee
	// add to recipient
	to.Amount += msg.Amount
	log.Printf("AFTER: from.Amount=%d to.Amount=%d feePool.Amount=%d", from.Amount, to.Amount, feePool.Amount)
	// convert the accounts to bytes
	fromBytes, err = Marshal(from)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	toBytes, err = Marshal(to)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	feePoolBytes, err = Marshal(feePool)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	// Retain drained accounts only when they carry nonce state or core will advance the nonce after RLP.V2 delivery.
	request := &PluginStateWriteRequest{Sets: []*PluginSetOp{
		{Key: feePoolKey, Value: feePoolBytes},
		{Key: toKey, Value: toBytes},
	}}
	if from.Amount == 0 && from.Nonce == 0 && memo != "RLP.V2" {
		request.Deletes = []*PluginDeleteOp{{Key: fromKey}}
	} else {
		request.Sets = append(request.Sets, &PluginSetOp{Key: fromKey, Value: fromBytes})
	}
	resp, err := c.plugin.StateWrite(c, request)
	if err != nil {
		log.Printf("StateWrite internal error: %v", err)
		return &PluginDeliverResponse{Error: err}
	}
	if resp.Error != nil {
		log.Printf("StateWrite FSM error: %v", resp.Error)
		return &PluginDeliverResponse{Error: resp.Error}
	}
	log.Printf("StateWrite SUCCESS!")
	return &PluginDeliverResponse{}
}

var (
	accountPrefix = []byte{1} // store key prefix for accounts
	poolPrefix    = []byte{2} // store key prefix for pools
	paramsPrefix  = []byte{7} // store key prefix for governance parameters
)

// KeyForAccount() returns the state database key for an account
func KeyForAccount(addr []byte) []byte {
	return JoinLenPrefix(accountPrefix, addr)
}

// KeyForFeeParams() returns the state database key for governance controlled 'fee parameters'
func KeyForFeeParams() []byte {
	return JoinLenPrefix(paramsPrefix, []byte("/f/"))
}

// KeyForFeeParams() returns the state database key for governance controlled 'fee parameters'
func KeyForFeePool(chainId uint64) []byte {
	return JoinLenPrefix(poolPrefix, formatUint64(chainId))
}

func formatUint64(u uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, u)
	return b
}
