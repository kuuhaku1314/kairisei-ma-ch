package game

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"kairisei.local/server/internal/gamestate"
)

func itemExpiredAt(item gamestate.Item, unix int64) bool {
	return item.LimitTime > 0 && unix >= int64(item.LimitTime)
}

func (s *Account) ItemState() []gamestate.Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]gamestate.Item, 0, len(s.items))
	for _, item := range s.items {
		if item.Num > 0 {
			items = append(items, item)
		}
	}
	sort.Slice(items, func(left, right int) bool {
		return items[left].ItemID < items[right].ItemID
	})
	return items
}

func (s *Account) CardCategoryState() ([]gamestate.CardCategoryProfile, []gamestate.CardGroupProfile) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]gamestate.CardCategoryProfile(nil), s.cardCategoryProfiles...),
		cloneCardGroupProfiles(s.cardGroupProfiles)
}

func cloneCardGroupProfiles(source []gamestate.CardGroupProfile) []gamestate.CardGroupProfile {
	result := make([]gamestate.CardGroupProfile, len(source))
	for index, group := range source {
		result[index] = group
		result[index].MemberCardIDs = append([]int(nil), group.MemberCardIDs...)
	}
	return result
}

func (s *Account) ItemExchangeProfileState() map[int]gamestate.ItemExchangeProfile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make(map[int]gamestate.ItemExchangeProfile, len(s.itemExchangeProfiles))
	for itemID, profile := range s.itemExchangeProfiles {
		profile.Reward = cloneReward(profile.Reward)
		result[itemID] = profile
	}
	return result
}

func (s *Account) ItemLackTipState(index int) (gamestate.ItemLackTipProfile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	profile, exists := s.itemLackTipProfiles[index]
	if !exists {
		return gamestate.ItemLackTipProfile{}, errors.New("item lack-tip profile is unavailable")
	}
	links := make([]gamestate.ItemLackTipLink, len(profile.TextURLs))
	copy(links, profile.TextURLs)
	profile.TextURLs = links
	return profile, nil
}

func (s *Account) ItemCount(itemID int) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if itemID <= 0 {
		return 0
	}
	return s.items[itemID].Num
}

func (s *Account) ItemShopState() ([]gamestate.ItemShopTab, map[[2]int]int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	owned := make(map[[2]int]int, len(s.items)+len(s.stampIDs)+2)
	for itemID, item := range s.items {
		owned[[2]int{1, itemID}] = item.Num
	}
	for id := range s.stampIDs {
		owned[[2]int{2, id}] = 1
	}
	owned[[2]int{3, 0}], owned[[2]int{4, 0}] = s.cardContainerMax, s.cardMax
	tabs := s.itemShopBaseTabs()
	for ti := range tabs {
		visible := tabs[ti].Lineup[:0]
		for _, base := range tabs[ti].Lineup {
			lineup := s.configuredItemShopLineup(base)
			if len(lineup.Interiors) == 1 && lineup.Interiors[0].BuyType == 2 && owned[[2]int{2, lineup.Interiors[0].BuyTypeID}] != 0 {
				continue
			}
			visible = append(visible, lineup)
		}
		tabs[ti].Lineup = visible
	}
	return tabs, owned
}

type eventShopLineupState struct {
	Profile     gamestate.EventShopLineupProfile
	StockRemain int
}

type EventShopState struct {
	EventID      int
	PointItemID  int
	PointItemNum int
	Lineups      []eventShopLineupState
}

func (s *Account) EventShopState(eventID int) (EventShopState, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.eventShopStateLocked(eventID)
}

func (s *Account) eventShopStateLocked(eventID int) (EventShopState, error) {
	if eventID <= 0 {
		return EventShopState{}, errors.New("invalid event shop ID")
	}
	profile, published := s.eventShopProfiles[eventID]
	if !published {
		return EventShopState{}, errors.New("event shop is unavailable from official local data")
	}
	result := EventShopState{
		EventID:      profile.EventID,
		PointItemID:  profile.PointItemID,
		PointItemNum: s.items[profile.PointItemID].Num,
		Lineups:      make([]eventShopLineupState, len(profile.Lineups)),
	}
	for index, lineup := range profile.Lineups {
		remain := lineup.StockNum
		if remain > 0 {
			remain -= s.eventShopPurchases[lineup.LineupID]
			if remain < 0 {
				remain = 0
			}
		}
		lineup.Reward = cloneReward(lineup.Reward)
		result.Lineups[index] = eventShopLineupState{Profile: lineup, StockRemain: remain}
	}
	return result, nil
}

type tradeShopLineupState struct {
	Profile     gamestate.TradeShopLineupProfile
	StockRemain int
	IsNew       int8
}

// tradeShopOpen applies the operator switch and the optional opening window.
func tradeShopOpen(shop gamestate.TradeShopProfile, now int64) bool {
	return !shop.Disabled && (shop.EndTime <= 0 || now < int64(shop.EndTime)) && (shop.StartTime <= 0 || now >= int64(shop.StartTime))
}

type TradeShopState struct {
	Profile gamestate.TradeShopProfile
	Lineups []tradeShopLineupState
	Owns    []gamestate.TradeShopPointProfile
}

func (s *Account) TradeShopState() []TradeShopState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tradeShopStateLocked()
}

func (s *Account) tradeShopStateLocked() []TradeShopState {
	shopIDs := make([]int, 0, len(s.tradeShopProfiles))
	for shopID := range s.tradeShopProfiles {
		shopIDs = append(shopIDs, shopID)
	}
	sort.Ints(shopIDs)
	ownedCards := s.collectedCardIDsLocked()
	result := make([]TradeShopState, 0, len(shopIDs))
	ownedStacks := make(map[int]bool, len(s.stackCards))
	for _, stack := range s.stackCards {
		if stack.Num > 0 {
			ownedStacks[stack.CardID] = true
		}
	}
	for _, shopID := range shopIDs {
		profile := cloneTradeShopProfile(s.tradeShopProfiles[shopID])
		if !tradeShopOpen(profile, time.Now().Unix()) {
			continue
		}
		lineups := profile.Lineups[:0]
		for _, lineup := range profile.Lineups {
			if !lineup.Disabled {
				lineups = append(lineups, lineup)
			}
		}
		profile.Lineups = lineups
		if len(lineups) == 0 {
			continue
		}
		state := TradeShopState{
			Profile: profile,
			Lineups: make([]tradeShopLineupState, len(profile.Lineups)),
		}
		pointKeys := make(map[[2]int]struct{})
		for index, lineup := range profile.Lineups {
			remain := lineup.StockNum
			if len(lineup.Rewards) == 1 && s.ownsCollectionRewardLocked(lineup.Rewards[0]) {
				remain = 0
			}
			if remain > 0 {
				remain -= s.tradeShopPurchases[lineup.LineupID]
				if remain < 0 {
					remain = 0
				}
			}
			isNew := int8(0)
			if len(lineup.Rewards) == 1 && lineup.Rewards[0].Type == 6 {
				if _, owned := ownedCards[lineup.Rewards[0].RewardTypeID]; !owned {
					isNew = 1
				}
			}
			if len(lineup.Rewards) == 1 && lineup.Rewards[0].Type == 13 && !ownedStacks[lineup.Rewards[0].RewardTypeID] {
				isNew = 1
			}
			state.Lineups[index] = tradeShopLineupState{
				Profile:     lineup,
				StockRemain: remain,
				IsNew:       isNew,
			}
			for _, price := range lineup.Prices {
				key := [2]int{price.Type, price.ID}
				if _, exists := pointKeys[key]; exists {
					continue
				}
				pointKeys[key] = struct{}{}
				owned := price
				owned.Num = s.items[price.ID].Num
				state.Owns = append(state.Owns, owned)
			}
		}
		sort.Slice(state.Owns, func(left, right int) bool {
			if state.Owns[left].Type != state.Owns[right].Type {
				return state.Owns[left].Type < state.Owns[right].Type
			}
			return state.Owns[left].ID < state.Owns[right].ID
		})
		result = append(result, state)
	}
	return result
}

type itemExchangeResult struct {
	Item   gamestate.Item
	Reward PresentReceiveResult
}

func (s *Account) ExchangeItem(itemID int, changeSets int) (itemExchangeResult, error) {
	if itemID <= 0 || changeSets <= 0 {
		return itemExchangeResult{}, errors.New("invalid item exchange selection")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	profile, published := s.itemExchangeProfiles[itemID]
	if !published || profile.IsAppearEvent != 0 {
		return itemExchangeResult{}, errors.New("item exchange is unavailable from official local data")
	}
	return s.exchangeItemLocked(itemID, profile.NeedNum, changeSets, profile.Reward)
}

// Each exchange has one price and one reward. Prepare the whole quantity as a
// single grant so a failed card, sphere or buddy cannot leave a partial batch.
func (s *Account) exchangeItemLocked(itemID, price, count int, reward gamestate.Reward) (itemExchangeResult, error) {
	item := s.items[itemID]
	if price <= 0 || count > item.Num/price {
		return itemExchangeResult{}, ErrInsufficientMaterials
	}
	if itemExpiredAt(item, time.Now().Unix()) {
		return itemExchangeResult{}, ErrItemExpired
	}
	if reward.Num <= 0 || reward.Num > math.MaxInt32/count {
		return itemExchangeResult{}, errors.New("item exchange reward overflows")
	}
	reward.Num *= count
	if err := s.validateLocalTradeRewardLocked(reward); err != nil {
		return itemExchangeResult{}, err
	}

	// The price and reward can refer to the same item. Check capacity against
	// the paid balance and restore it on either validation or grant failure.
	previous := item
	item.Num -= price * count
	s.items[itemID] = item
	result := PresentReceiveResult{}
	err := s.validateRewardBatchCapacityLocked([]gamestate.Reward{reward})
	if err == nil {
		err = s.applyRewardLocked(reward, &result)
	}
	if err != nil {
		s.items[itemID] = previous
		return itemExchangeResult{}, err
	}
	return itemExchangeResult{Item: s.items[itemID], Reward: result}, nil
}

func (s *Account) validateLocalTradeRewardLocked(reward gamestate.Reward) error {
	if gamestate.IsCollectionReward(reward.Type) {
		return s.validateRewardLocked(reward)
	}
	if reward.Num <= 0 || reward.CardSkillLevels == nil {
		return errors.New("local trade reward is incomplete")
	}
	switch reward.Type {
	case 4, 10, 12:
		if reward.RewardTypeID != 0 {
			return errors.New("local trade scalar reward has an unexpected ID")
		}
	case 6:
		if _, exists := s.cardTemplates[reward.RewardTypeID]; !exists ||
			reward.CardLevel < 1 || reward.CardFame < 1 || reward.CardLove < 0 ||
			len(reward.CardSkillLevels) == 0 {
			return errors.New("local trade references an invalid card reward")
		}
	case 8:
		if _, exists := s.itemDefinitions[reward.RewardTypeID]; !exists {
			return errors.New("local trade references an unknown item reward")
		}
	case 13:
		if _, exists := s.stackCardTemplates[reward.RewardTypeID]; exists {
			return nil
		}
		return errors.New("local trade references an unknown stack-card reward")
	case 15:
		if _, exists := s.sphereDefinitions[reward.RewardTypeID]; !exists {
			return errors.New("local trade references an unknown sphere reward")
		}
	case 19:
		if _, exists := s.buddyDefinitions[reward.RewardTypeID]; !exists {
			return errors.New("local trade references an unknown buddy reward")
		}
	default:
		return fmt.Errorf("unsupported local trade reward type %d", reward.Type)
	}
	return nil
}

type itemUseResult struct {
	Item gamestate.Item
	AP   apStatus
	BP   BattlePointStatus
}

func (s *Account) UseItem(itemID int) (itemUseResult, error) {
	if itemID <= 0 {
		return itemUseResult{}, errors.New("invalid item ID")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	item, exists := s.items[itemID]
	if !exists || item.Num <= 0 {
		return itemUseResult{}, ErrInsufficientMaterials
	}
	definition, exists := s.itemDefinitions[itemID]
	if !exists {
		return itemUseResult{}, errors.New("unknown item definition")
	}
	now := time.Now()
	if itemExpiredAt(item, now.Unix()) {
		return itemUseResult{}, ErrItemExpired
	}
	s.refreshAPLocked(now)
	s.refreshBattlePointsLocked(now)
	switch definition.Function {
	case "BP_HEAL_FULL", "BP_HEAL_HALF", "BP_HEAL_30":
		if s.bp >= s.bpMax {
			return itemUseResult{}, &BusinessError{-1, "体力已满，无需使用恢复药。"}
		}
		heal := s.bpMax
		if definition.Function == "BP_HEAL_HALF" {
			heal = (s.bpMax + 1) / 2
		}
		if definition.Function == "BP_HEAL_30" {
			heal = 30
		}
		if int64(s.bp)+int64(heal) > math.MaxInt32 {
			return itemUseResult{}, &BusinessError{-1, "体力数值过大，无法继续恢复。"}
		}
		s.bp += heal
		if s.bp >= s.bpMax {
			s.bpNextRecovery = time.Time{}
		}
	case "AP_HEAL_FULL", "AP_HEAL_1":
		if s.ap >= s.apMax {
			return itemUseResult{}, &BusinessError{-1, "精力已满，无需使用恢复药。"}
		}
		heal := s.apMax
		if definition.Function == "AP_HEAL_1" {
			heal = 1
		}
		s.ap = min(s.apMax, s.ap+heal)
		if s.ap == s.apMax {
			s.apNextRecovery = time.Time{}
		}
	default:
		return itemUseResult{}, errors.New("item cannot be used directly")
	}
	item.Num--
	s.items[itemID] = item
	return itemUseResult{
		Item: item,
		AP:   s.apStatusLocked(now),
		BP:   s.battlePointStatusLocked(now),
	}, nil
}

type ItemShopBuyResult struct {
	Items    []gamestate.Item
	StampIDs []int
}

func (s *Account) BuyItemShop(lineupID int, buyNum int) (ItemShopBuyResult, error) {
	if lineupID <= 0 || buyNum <= 0 {
		return ItemShopBuyResult{}, errors.New("invalid item shop purchase")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var selected *gamestate.ItemShopLineup
	now := time.Now()
	tabs := s.itemShopBaseTabs()
	for tabIndex := range tabs {
		for lineupIndex := range tabs[tabIndex].Lineup {
			lineup := &tabs[tabIndex].Lineup[lineupIndex]
			if lineup.LineupID == lineupID {
				configured := s.itemShopLineupAt(*lineup, now)
				selected = &configured
				break
			}
		}
	}
	if selected == nil || selected.Disabled {
		return ItemShopBuyResult{}, &BusinessError{-3600, "该商品已下架，请重新选择。"}
	}
	if selected.StockType != 0 && buyNum > selected.StockRemain {
		return ItemShopBuyResult{}, &BusinessError{-1, "该商品的限购次数已用完。"}
	}
	if int64(s.itemShopPurchases[lineupID])+int64(buyNum) > math.MaxInt32 {
		return ItemShopBuyResult{}, errors.New("item-shop purchase count overflow")
	}
	if buyNum > selected.BuyNumMax {
		return ItemShopBuyResult{}, &BusinessError{-1, "超过单次购买数量上限。"}
	}
	if selected.PayType != 1 && selected.PayType != 3 {
		return ItemShopBuyResult{}, errors.New("unsupported item shop payment type")
	}
	cost := int64(selected.Price) * int64(buyNum)
	if cost <= 0 || cost > int64(math.MaxInt) {
		return ItemShopBuyResult{}, errors.New("item shop purchase cost is invalid")
	}
	switch selected.PayType {
	case 1:
		if cost > int64(s.gold) {
			return ItemShopBuyResult{}, ErrInsufficientGold
		}
	case 3:
		if cost > int64(s.coin)+int64(s.coinFree) {
			return ItemShopBuyResult{}, ErrInsufficientCrystals
		}
	}
	result := ItemShopBuyResult{Items: []gamestate.Item{}, StampIDs: []int{}}
	for _, interior := range selected.Interiors {
		addition := int64(interior.Num) * int64(buyNum)
		if addition <= 0 || addition > math.MaxInt32 {
			return ItemShopBuyResult{}, errors.New("invalid product quantity")
		}
		switch interior.BuyType {
		case 1:
			definition, exists := s.itemDefinitions[interior.BuyTypeID]
			if !exists {
				return ItemShopBuyResult{}, errors.New("unknown item shop item")
			}
			if int64(s.items[interior.BuyTypeID].Num)+addition > int64(definition.MaxOwned) {
				return ItemShopBuyResult{}, errItemCapacity
			}
		case 2:
			_, known := s.collectionRewardIDs[[2]int{16, interior.BuyTypeID}]
			_, owned := s.stampIDs[interior.BuyTypeID]
			if !known || owned || addition != 1 {
				return ItemShopBuyResult{}, &BusinessError{-1, "表情不存在或已经拥有。"}
			}
		case 3:
			if int64(s.cardContainerMax)+addition > CardCapacityLimit {
				return ItemShopBuyResult{}, &BusinessError{-1, "卡牌仓库容量已达到可扩展上限。"}
			}
		case 4:
			if int64(s.cardMax)+addition > CardCapacityLimit {
				return ItemShopBuyResult{}, &BusinessError{-1, "卡牌容量已达到可扩展上限。"}
			}
		default:
			return ItemShopBuyResult{}, errors.New("unsupported item shop interior")
		}
	}
	switch selected.PayType {
	case 1:
		s.gold -= int(cost)
	case 3:
		freeSpend := min(s.coinFree, int(cost))
		s.coinFree -= freeSpend
		s.coin -= int(cost) - freeSpend
	}
	for _, entry := range selected.Interiors {
		switch entry.BuyType {
		case 1:
			current := s.items[entry.BuyTypeID]
			current.ItemID = entry.BuyTypeID
			current.Num += entry.Num * buyNum
			s.items[current.ItemID] = current
			result.Items = append(result.Items, current)
		case 2:
			if s.stampIDs == nil {
				s.stampIDs = map[int]struct{}{}
			}
			s.stampIDs[entry.BuyTypeID] = struct{}{}
			result.StampIDs = append(result.StampIDs, entry.BuyTypeID)
		case 3:
			s.cardContainerMax += entry.Num * buyNum
		case 4:
			s.cardMax += entry.Num * buyNum
		}
	}
	sort.Slice(result.Items, func(i, j int) bool { return result.Items[i].ItemID < result.Items[j].ItemID })
	s.recordItemShopPurchase(lineupID, buyNum, now)
	return result, nil
}

type eventShopBuyResult struct {
	UseItem    gamestate.Item
	LineupName string
	Price      int
	Shop       EventShopState
}

func (s *Account) BuyEventShop(lineupID int) (eventShopBuyResult, error) {
	if lineupID <= 0 {
		return eventShopBuyResult{}, errors.New("invalid event shop lineup")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var eventID int
	var pointItemID int
	var selected *gamestate.EventShopLineupProfile
	for _, profile := range s.eventShopProfiles {
		for index := range profile.Lineups {
			if profile.Lineups[index].LineupID != lineupID {
				continue
			}
			lineup := profile.Lineups[index]
			selected = &lineup
			eventID = profile.EventID
			pointItemID = profile.PointItemID
			break
		}
		if selected != nil {
			break
		}
	}
	if selected == nil {
		return eventShopBuyResult{}, errors.New("event shop lineup is unavailable from official local data")
	}
	if selected.StockNum > 0 && s.eventShopPurchases[lineupID] >= selected.StockNum {
		return eventShopBuyResult{}, &BusinessError{-3702, "该商品兑换次数已用完。"}
	}
	exchange, err := s.exchangeItemLocked(pointItemID, selected.Price, 1, selected.Reward)
	if err != nil {
		return eventShopBuyResult{}, err
	}
	s.eventShopPurchases[lineupID]++
	shop, err := s.eventShopStateLocked(eventID)
	if err != nil {
		return eventShopBuyResult{}, err
	}
	return eventShopBuyResult{
		UseItem:    exchange.Item,
		LineupName: selected.Name,
		Price:      selected.Price,
		Shop:       shop,
	}, nil
}

type tradeShopBuyResult struct {
	LineupName string
	Shops      []TradeShopState
	Decks      []DeckInfo
}

func (s *Account) BuyTradeShop(lineupID int, num int, uniqueIDs []int64) (tradeShopBuyResult, error) {
	if lineupID <= 0 || num <= 0 || len(uniqueIDs) != 0 {
		return tradeShopBuyResult{}, errors.New("invalid trade shop purchase")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var selected *gamestate.TradeShopLineupProfile
	for _, shop := range s.tradeShopProfiles {
		if !tradeShopOpen(shop, time.Now().Unix()) {
			continue
		}
		for index := range shop.Lineups {
			if shop.Lineups[index].LineupID != lineupID || shop.Lineups[index].Disabled {
				continue
			}
			lineup := shop.Lineups[index]
			selected = &lineup
			break
		}
		if selected != nil {
			break
		}
	}
	if selected == nil || len(selected.Prices) != 1 || len(selected.Rewards) != 1 {
		return tradeShopBuyResult{}, &BusinessError{-6301, "该兑换商品已下架，请重新打开兑换所。"}
	}
	reward := selected.Rewards[0]
	if gamestate.IsCollectionReward(reward.Type) && (num != 1 || s.ownsCollectionRewardLocked(reward)) {
		return tradeShopBuyResult{}, &BusinessError{-6301, "该皮肤、对话、表情或称号已经拥有，或本次兑换数量不是1。"}
	}
	purchased := s.tradeShopPurchases[lineupID]
	if selected.StockNum > 0 && num > selected.StockNum-purchased {
		return tradeShopBuyResult{}, &BusinessError{-6301, "该商品兑换次数已用完。"}
	}
	if num > math.MaxInt-purchased {
		return tradeShopBuyResult{}, errors.New("trade shop purchase count overflows")
	}
	price := selected.Prices[0]
	if price.Type != 4 || price.ID <= 0 || price.Num <= 0 {
		return tradeShopBuyResult{}, errors.New("unsupported trade shop price")
	}
	if _, err := s.exchangeItemLocked(price.ID, price.Num, num, reward); err != nil {
		return tradeShopBuyResult{}, err
	}
	s.tradeShopPurchases[lineupID] += num
	return tradeShopBuyResult{
		LineupName: selected.LineupName,
		Shops:      s.tradeShopStateLocked(),
		Decks:      s.rankedDecksLocked(s.decks),
	}, nil
}

func cloneItemShopTabs(source []gamestate.ItemShopTab) []gamestate.ItemShopTab {
	result := make([]gamestate.ItemShopTab, len(source))
	for tabIndex, tab := range source {
		result[tabIndex].TabType = tab.TabType
		result[tabIndex].Lineup = make([]gamestate.ItemShopLineup, len(tab.Lineup))
		for lineupIndex, lineup := range tab.Lineup {
			result[tabIndex].Lineup[lineupIndex] = lineup
			result[tabIndex].Lineup[lineupIndex].Interiors = append(
				[]gamestate.ItemShopInterior(nil),
				lineup.Interiors...,
			)
		}
	}
	return result
}

func cloneEventShopProfile(source gamestate.EventShopProfile) gamestate.EventShopProfile {
	result := source
	result.Lineups = make([]gamestate.EventShopLineupProfile, len(source.Lineups))
	for index, lineup := range source.Lineups {
		result.Lineups[index] = lineup
		result.Lineups[index].Reward = cloneReward(lineup.Reward)
	}
	return result
}

func cloneTradeShopProfile(source gamestate.TradeShopProfile) gamestate.TradeShopProfile {
	result := source
	result.Lineups = make([]gamestate.TradeShopLineupProfile, len(source.Lineups))
	for lineupIndex, lineup := range source.Lineups {
		result.Lineups[lineupIndex] = lineup
		result.Lineups[lineupIndex].Prices = make([]gamestate.TradeShopPointProfile, len(lineup.Prices))
		for priceIndex, price := range lineup.Prices {
			result.Lineups[lineupIndex].Prices[priceIndex] = price
			result.Lineups[lineupIndex].Prices[priceIndex].PointCardCondition = make(
				[]gamestate.TradeShopPointCardCondition,
				len(price.PointCardCondition),
			)
			copy(result.Lineups[lineupIndex].Prices[priceIndex].PointCardCondition, price.PointCardCondition)
		}
		result.Lineups[lineupIndex].Rewards = cloneRewards(lineup.Rewards)
	}
	return result
}
