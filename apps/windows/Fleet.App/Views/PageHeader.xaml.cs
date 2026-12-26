// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using System.Runtime.CompilerServices;
using Microsoft.UI.Xaml.Markup;

namespace Fleet.App.Views;

/// <summary>The top of every page: one sentence that says how things are, and what can be done.</summary>
[ContentProperty(Name = nameof(Actions))]
public sealed partial class PageHeader : UserControl, INotifyPropertyChanged
{
    public event PropertyChangedEventHandler? PropertyChanged;

    public PageHeader() => InitializeComponent();

    public string Title { get; set { field = value; Tell(); Tell(nameof(Lines)); } } = "";
    public string Subtitle { get; set { field = value; Tell(); Tell(nameof(HasSubtitle)); } } = "";
    /// <summary>A name stays on one line; a sentence is split in the middle.</summary>
    public bool IsName { get; set { field = value; Tell(nameof(Lines)); } }
    public string Lines => IsName ? Title : Wording.InTwo(Title);
    public bool HasSubtitle => Subtitle.Length > 0;
    public UIElement? Actions { get; set { field = value; Tell(); } }

    public void Say((string Title, string More) words) => (Title, Subtitle) = words;

    /// <summary>In a small window the type is smaller, and what can be done stands below.</summary>
    private void Fit(object sender, SizeChangedEventArgs args)
    {
        var width = args.NewSize.Width;
        Large.FontSize = width < 860 ? 44 : (double)Application.Current.Resources["TypeSentence"];
        Large.LineHeight = Large.FontSize * 1.08;
        var below = width < 640;
        Grid.SetRow(Place, below ? 1 : 0);
        Grid.SetColumn(Place, below ? 0 : 1);
        Grid.SetColumnSpan(Said, below ? 2 : 1);
    }

    private void Tell([CallerMemberName] string name = "") => PropertyChanged?.Invoke(this, new PropertyChangedEventArgs(name));
}
