package store

import (
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestSportsShoeRecallKeepsFootwearWithoutCheapSiblingCategories(t *testing.T) {
	items := []domain.ProductCard{
		{ProductID: "p_running", Name: "轻量跑步鞋", CategoryID: "c_dataset_clothes", Tags: []string{"服饰运动", "跑步鞋"}},
		{ProductID: "p_sneaker", Name: "休闲运动鞋", CategoryID: "c_dataset_clothes", SellingPoints: []string{"男鞋"}},
		{ProductID: "p_shorts", Name: "运动短裤", CategoryID: "c_dataset_clothes", Tags: []string{"服饰运动", "短裤", "透气"}},
		{ProductID: "p_hat", Name: "轻量遮阳帽", CategoryID: "c_dataset_clothes", Tags: []string{"服饰运动", "帽子"}},
		{ProductID: "p_ball", Name: "篮球", CategoryID: "c_dataset_clothes", Tags: []string{"服饰运动", "球类"}},
		{ProductID: "p_insole", Name: "运动鞋专用鞋垫", CategoryID: "c_dataset_clothes", Tags: []string{"服饰运动", "鞋垫"}},
		{ProductID: "p_new", Name: "新款运动鞋", CategoryID: "c_parent"},
	}
	got := rankProductSearchResults("运动鞋 轻便 透气", items)
	ids := productIDs(got)
	if len(ids) != 3 {
		t.Fatal(ids)
	}
	for _, id := range ids {
		if id != "p_running" && id != "p_sneaker" && id != "p_new" {
			t.Fatal(ids)
		}
	}
	accessories := productIDs(rankProductSearchResults("运动鞋 鞋垫", items))
	if len(accessories) != 1 || accessories[0] != "p_insole" {
		t.Fatal("footwear guard changed accessory search", accessories)
	}
}
